package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func checkKubernetesPublicDiagnostic(t *testing.T, err error, marker string) {
	t.Helper()
	var decode *json.UnmarshalTypeError
	if errors.As(err, &decode) || errors.Is(err, jsonstrict.ErrDuplicateKey) {
		t.Error("public release error retains a raw Kubernetes parser/decode cause")
	}
	var check func(error)
	check = func(current error) {
		if current == nil {
			return
		}
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			formatted := fmt.Sprintf(format, current)
			if strings.Contains(formatted, marker) || strings.Contains(formatted, "cannot unmarshal") {
				t.Errorf("format %s exposed an upstream diagnostic in the release error chain", format)
			}
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				check(child)
			}
		} else {
			check(errors.Unwrap(current))
		}
	}
	check(err)
}

func TestKubernetesPrivateDiagnosticsNeverReachReleaseLedger(t *testing.T) {
	for _, step := range []string{store.ReleaseStepCordon, store.ReleaseStepDrain} {
		for _, malformed := range []string{"duplicate", "decode"} {
			t.Run(step+"/"+malformed, func(t *testing.T) {
				// Actual prepared dispatch and controlled release admission, native
				// Git and SQLite; only platform HTTP replies are synthetic.
				f := newCreateRecoveryFixture(t)
				f.dispatch(t, false)
				ctx := context.Background()
				stored, err := f.db.GetCapacityClaim(ctx, f.task.ID, f.attempt.ID)
				if err != nil {
					t.Fatal(err)
				}
				node, err := capacity.DynamicHostname(stored.VMID, stored.Generation)
				if err != nil {
					t.Fatal(err)
				}
				claim := Claim{ID: stored.ID, TaskID: stored.TaskID, AttemptID: stored.AttemptID, VMID: stored.VMID, Generation: stored.Generation, KubeNode: node}
				if _, _, err = f.db.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: node}); err != nil {
					t.Fatal(err)
				}
				if step == store.ReleaseStepDrain {
					if err = f.db.UpdateReleaseProgress(ctx, claim.TaskID, claim.AttemptID, store.ReleaseStepCordon, store.ReleaseStateCompleted, ""); err != nil {
						t.Fatal(err)
					}
				}
				const marker = "synthetic-private-kubernetes-diagnostic"
				var requests atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					if (step == store.ReleaseStepDrain && (r.Method != http.MethodGet || !strings.Contains(r.URL.Path, "/jobs/"))) || (step == store.ReleaseStepCordon && (r.Method != http.MethodPatch || !strings.Contains(r.URL.Path, "/nodes/"))) {
						t.Errorf("unexpected request %s", r.Method)
					}
					if malformed == "duplicate" {
						fmt.Fprintf(w, `{%q:0,%q:1}`, marker, marker)
					} else if step == store.ReleaseStepCordon {
						fmt.Fprintf(w, `{"spec":{"unschedulable":%q}}`, marker)
					} else {
						fmt.Fprintf(w, `{"status":{"active":%q}}`, marker)
					}
				}))
				defer server.Close()
				runtime := k3s.NewProductionKubernetesRuntime(k3s.KubernetesConfig{BaseURL: server.URL, Namespace: "test", Token: "synthetic-api-token", WorkerImage: "worker:test", ServiceAccount: "worker"})
				assemble := func() *CapacityAdapter {
					ops := NewReleaseOperations(runtime, stubProxmoxLifecycle{}).WithRouteSource(f.db)
					adapter, err := NewControlledCapacityAdapter(f.db, capacity.NewManager(f.platform, capacity.VMIDRange{Min: 3000, Max: 3899}), CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: ops}, f.control)
					if err != nil {
						t.Fatal(err)
					}
					return adapter
				}
				first := assemble().Release(ctx, claim)
				progress, err := f.db.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
				if first == nil || err != nil || progress.Step != step || progress.State != store.ReleaseStateUnknown || requests.Load() != 1 {
					t.Fatal("missing production UNKNOWN checkpoint", first, err, progress.State, requests.Load())
				}
				if errors.Is(first, k3s.ErrUnknown) != (step == store.ReleaseStepCordon) {
					t.Fatal("parser redaction changed mutation/observation classification")
				}
				checkKubernetesPublicDiagnostic(t, first, marker)
				if strings.Contains(progress.ErrorSummary, marker) || strings.Contains(progress.ErrorSummary, "cannot unmarshal") {
					t.Error("upstream Kubernetes diagnostic reached the durable UNKNOWN summary")
				}
				beforeHandle, herr := f.db.GetExecutionHandle(ctx, claim.AttemptID)
				beforeClaim, cerr := f.db.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
				if herr != nil || cerr != nil {
					t.Fatal("lost original release ownership", herr, cerr)
				}
				f.restart(t)
				second := assemble().Release(ctx, claim)
				if second == nil || requests.Load() != 1 {
					t.Fatal("UNKNOWN release was replayed", second, requests.Load())
				}
				checkKubernetesPublicDiagnostic(t, second, marker)
				afterHandle, herr := f.db.GetExecutionHandle(ctx, claim.AttemptID)
				afterClaim, cerr := f.db.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
				if herr != nil || cerr != nil || afterHandle != beforeHandle || afterClaim != beforeClaim {
					t.Fatal("UNKNOWN lost its original handle/claim", herr, cerr)
				}
				again, err := f.db.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
				if err != nil || again != progress || f.posts.Load() != 1 || f.starts() != 0 {
					t.Fatal("reopen changed the original durable operation", err)
				}
			})
		}
	}
}
