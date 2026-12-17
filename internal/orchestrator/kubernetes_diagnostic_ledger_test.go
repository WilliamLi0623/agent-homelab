package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	t.Parallel()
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
					// Restack adaptation (CTL-PR09/PR11): a production runtime
					// cleans up only with the durable pin, as assembled in
					// cmd/controller (WithExecutionSource).
					ops := NewReleaseOperations(runtime, stubProxmoxLifecycle{}).WithRouteSource(f.db).WithExecutionSource(f.db)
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

// Record both boundaries in one trace, including read-only identity checks.
type listEvidencePlatform struct {
	calls *[]string
	vmid  int
	node  string
}

func (p listEvidencePlatform) VerifyIdentity(context.Context, capacity.Node) error {
	*p.calls = append(*p.calls, "verify-worker")
	return nil
}
func (p listEvidencePlatform) Stop(context.Context, int) error {
	*p.calls = append(*p.calls, "stop-worker")
	return nil
}
func (p listEvidencePlatform) Destroy(context.Context, int) error {
	*p.calls = append(*p.calls, "destroy-worker")
	return nil
}
func (p listEvidencePlatform) Observe(context.Context, int) (capacity.Node, error) {
	*p.calls = append(*p.calls, "observe-worker")
	return capacity.Node{VMID: p.vmid, KubeNode: p.node, State: capacity.NodeStopped}, nil
}

func TestPodListEvidenceAndDeleteDiagnosticsAtReleaseBoundary(t *testing.T) {
	t.Parallel()
	const complete = `{"kind":"PodList","apiVersion":"v1","items":[]}`
	const marker = "synthetic-private-pod-name"
	for _, phase := range []string{"cleanup", "drain", "post-delete"} {
		for _, tc := range []struct {
			name, body string
			valid      bool
		}{
			{"complete", complete, true},
			{"foreign-kind", `{"kind":"NodeList","apiVersion":"v1","items":[]}`, false},
			{"foreign-version", `{"kind":"PodList","apiVersion":"batch/v1","items":[]}`, false},
			{"remaining", `{"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":1},"items":[]}`, false},
			{"malformed-remaining", `{"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":"0"},"items":[]}`, false},
			{"foreign-delete", complete, false},
		} {
			if tc.name == "foreign-delete" && phase != "post-delete" {
				continue
			}
			t.Run(phase+"/"+tc.name, func(t *testing.T) {
				ctx := context.Background()
				db, path, task, attempt := p18Fixture(t)
				manager := capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899})
				config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}
				claim, err := NewCapacityAdapterWithConfig(db, manager, config).Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
				if err != nil {
					t.Fatal(err)
				}
				var calls []string
				lists := 0
				runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", DrainPollInterval: time.Millisecond, HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
					switch {
					case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/nodes/"+claim.KubeNode:
						calls = append(calls, "cordon")
						return syntheticReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+claim.KubeNode+`"},"spec":{"unschedulable":true}}`)
					case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/"):
						calls = append(calls, "read-job")
						return kubeNotFoundReply(r)
					case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/codex/pods":
						calls = append(calls, "cleanup-list")
						if phase == "cleanup" {
							return syntheticReply(200, tc.body)
						}
						return syntheticReply(200, complete)
					case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
						calls = append(calls, "drain-list")
						lists++
						if phase == "post-delete" && lists == 1 {
							return syntheticReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"`+marker+`","namespace":"codex","uid":"pod-uid"},"spec":{"nodeName":"`+claim.KubeNode+`"},"status":{"phase":"Running"}}]}`)
						}
						return syntheticReply(200, tc.body)
					case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/codex/pods/"+marker:
						calls = append(calls, "delete-pod")
						var body struct{ Preconditions struct{ UID string } }
						if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Preconditions.UID != "pod-uid" {
							t.Fatal("missing UID-bound deletion", err)
						}
						kind := "Pod"
						if tc.name == "foreign-delete" {
							kind = "Node"
						}
						return syntheticReply(200, `{"kind":"`+kind+`","apiVersion":"v1","metadata":{"name":"`+marker+`","namespace":"codex","uid":"pod-uid"}}`)
					case r.URL.Path == "/api/v1/nodes/"+claim.KubeNode:
						calls = append(calls, r.Method+"-node")
						if r.Method == http.MethodDelete {
							return syntheticReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+claim.KubeNode+`"}}`)
						}
						return kubeNotFoundReply(r)
					default:
						t.Fatalf("unexpected platform call %s %s", r.Method, r.URL.Path)
						return nil, nil
					}
				})}})
				assemble := func() *CapacityAdapter {
					config.ReleaseOperations = NewReleaseOperations(runtime, listEvidencePlatform{&calls, claim.VMID, claim.KubeNode}).WithRouteSource(db)
					return NewCapacityAdapterWithConfig(db, manager, config)
				}
				first := assemble().Release(ctx, claim)
				progress, perr := db.GetReleaseProgress(ctx, task.ID, attempt.ID)
				handle, herr := db.GetExecutionHandle(ctx, attempt.ID)
				reserved, cerr := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
				want := []string{"cordon", "read-job", "read-job", "cleanup-list"}
				if phase != "cleanup" || tc.valid {
					want = append(want, "cordon", "drain-list")
				}
				if phase == "post-delete" {
					want = append(want, "delete-pod")
					if tc.name != "foreign-delete" {
						want = append(want, "drain-list")
					}
				}
				if tc.valid {
					want = append(want, "verify-worker", "stop-worker", "DELETE-node", "GET-node", "verify-worker", "stop-worker", "observe-worker", "destroy-worker")
					if first != nil || perr != nil || herr != nil || progress.Step != store.ReleaseStepDone || progress.State != store.ReleaseStateCompleted || handle.State != "RELEASED" || !errors.Is(cerr, store.ErrCapacityClaimNotFound) {
						t.Fatalf("complete list did not finish release: %v / %v / %v / %v", first, perr, herr, cerr)
					}
				} else {
					if !errors.Is(first, k3s.ErrUnknown) || perr != nil || herr != nil || cerr != nil || progress.Step != store.ReleaseStepDrain || progress.State != store.ReleaseStateUnknown || handle.OperationKind != store.ExecutionOperationRelease || !handle.Unresolved() {
						t.Errorf("unproven evidence advanced release: %v, progress=%s/%s, handle=%s, reads=%v/%v/%v", first, progress.Step, progress.State, handle.State, perr, herr, cerr)
					}
					checkKubernetesPublicDiagnostic(t, first, marker)
					if strings.Contains(progress.ErrorSummary, marker) {
						t.Error("upstream Pod name reached durable summary")
					}
					db = p18Reopen(t, db, path)
					if second := assemble().Release(ctx, claim); !errors.Is(second, ErrCapacityReleaseUnsafe) {
						t.Errorf("unresolved release retry=%v", second)
					}
					after, e1 := db.GetReleaseProgress(ctx, task.ID, attempt.ID)
					afterHandle, e2 := db.GetExecutionHandle(ctx, attempt.ID)
					afterClaim, e3 := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
					if e1 != nil || e2 != nil || e3 != nil || after != progress || afterHandle != handle || afterClaim != reserved {
						t.Error("reopen changed unresolved release, handle or claim")
					}
				}
				if !reflect.DeepEqual(calls, want) {
					t.Errorf("platform sequence=%v, want %v", calls, want)
				}
			})
		}
	}
}
