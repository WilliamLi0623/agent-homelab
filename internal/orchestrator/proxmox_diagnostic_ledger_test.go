package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type diagnosticTransport func(*http.Request) (*http.Response, error)

func (f diagnosticTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProxmoxPrivateDiagnosticsNeverReachReleaseLedger(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"redirect-body", "malformed-location", "transport", "receipt-duplicate", "foreign-receipt", "status-duplicate", "status-exit", "status-transport"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			db, path, task, attempt := p18Fixture(t)
			manager := capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899})
			config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &overlapOps{}}
			claim, err := NewCapacityAdapterWithConfig(db, manager, config).Create(ctx, ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := db.EnsureReleaseProgress(ctx, store.ReleaseProgressRequest{TaskID: claim.TaskID, AttemptID: claim.AttemptID, VMID: claim.VMID, Generation: claim.Generation, KubeNode: claim.KubeNode}); err != nil {
				t.Fatal(err)
			}
			if err := db.UpdateReleaseProgress(ctx, claim.TaskID, claim.AttemptID, store.ReleaseStepVerifyStopped, store.ReleaseStateCompleted, ""); err != nil {
				t.Fatal(err)
			}
			const marker = "synthetic-private-upstream-diagnostic"
			// Even a correctly bound UPID can contain private upstream text in
			// its opaque fields. Neither it nor the exit diagnostic is public.
			upid := fmt.Sprintf("UPID:pve-node:00000001:00000001:00000001:vzdestroy:%d:%s:", claim.VMID, marker)
			var deletes, redirected atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirected" {
					redirected.Add(1)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if r.Method == http.MethodDelete {
					switch kind {
					case "redirect-body":
						w.Header().Set("Location", "/redirected")
						w.WriteHeader(http.StatusFound)
						fmt.Fprint(w, marker)
					case "malformed-location":
						w.Header().Set("Location", "http://["+marker)
						w.WriteHeader(http.StatusFound)
					case "receipt-duplicate":
						fmt.Fprintf(w, `{"data":%q,%q:0,%q:1}`, upid, marker, marker)
					case "foreign-receipt":
						fmt.Fprintf(w, `{"data":%q}`, marker)
					default:
						fmt.Fprintf(w, `{"data":%q}`, upid)
					}
					return
				}
				switch kind {
				case "status-duplicate":
					fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":"OK",%q:0,%q:1}}`, marker, marker)
				case "status-exit":
					fmt.Fprintf(w, `{"data":{"status":"stopped","exitstatus":%q}}`, marker)
				default:
					t.Errorf("unexpected task read for %s", kind)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()
			client := server.Client()
			transport := client.Transport
			client.Transport = diagnosticTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodDelete {
					deletes.Add(1)
				}
				if kind == "transport" || (kind == "status-transport" && r.Method == http.MethodGet) {
					return nil, errors.New(marker)
				}
				return transport.RoundTrip(r)
			})
			runtime := capacity.NewProxmoxRuntime(capacity.ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Range: capacity.VMIDRange{Min: 3000, Max: 3899}, Client: client})
			config.ReleaseOperations = &proxmoxDestroyOps{runtime: runtime}
			firstErr := NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim)
			before, perr := db.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
			handleBefore, herr := db.GetExecutionHandle(ctx, claim.AttemptID)
			claimBefore, cerr := db.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
			if !errors.Is(firstErr, capacity.ErrUnknown) || perr != nil || herr != nil || cerr != nil || before.Step != store.ReleaseStepDestroy || before.State != store.ReleaseStateUnknown {
				t.Fatalf("unproven destroy did not retain UNKNOWN: err=%v progress=%+v/%v handle=%v claim=%v", firstErr, before, perr, herr, cerr)
			}
			if strings.Contains(firstErr.Error(), marker) || strings.Contains(before.ErrorSummary, marker) {
				t.Error("private upstream diagnostic escaped into returned error or durable release ledger")
			}
			db = p18Reopen(t, db, path)
			secondErr := NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim)
			after, perr := db.GetReleaseProgress(ctx, claim.TaskID, claim.AttemptID)
			handleAfter, herr := db.GetExecutionHandle(ctx, claim.AttemptID)
			claimAfter, cerr := db.GetCapacityClaim(ctx, claim.TaskID, claim.AttemptID)
			if secondErr == nil || perr != nil || herr != nil || cerr != nil || after != before || handleAfter != handleBefore || claimAfter != claimBefore || deletes.Load() != 1 || redirected.Load() != 0 {
				t.Fatalf("restart changed original UNKNOWN intent: err=%v progress=%+v/%v handle=%v claim=%v submissions=%d redirects=%d", secondErr, after, perr, herr, cerr, deletes.Load(), redirected.Load())
			}
			if _, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: "other", AttemptID: "other", Generation: "other", Priority: 1, VMID: claim.VMID}); !errors.Is(err, store.ErrCapacityClaimConflict) {
				t.Fatalf("original VMID is no longer reserved: %v", err)
			}
		})
	}
}
