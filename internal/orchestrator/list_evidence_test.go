package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func TestUnprovenInventoryKeepsCapacityReservationAcrossReopen(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"data":[{}]}`, `{"data":[null]}`, `{"data":[{"vmid":3000,"VMID":3001}]}`} {
		t.Run(body, func(t *testing.T) {
			db, path, task, attempt := p18Fixture(t)
			mutations, reads := 0, 0
			runtime := capacity.NewProxmoxRuntime(capacity.ProxmoxConfig{BaseURL: "https://example.invalid", Node: "pve-node", Range: capacity.VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet {
					mutations++
					return syntheticReply(500, `{}`)
				}
				reads++
				return syntheticReply(200, body)
			})}})
			manager := capacity.NewManager(runtime, capacity.VMIDRange{Min: 3000, Max: 3899})
			request := ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID}
			ctx := context.Background()
			// Unproven inventory is a failed READ: nothing was mutated, so it is
			// a refusal to proceed for now (audit P3), not an UNKNOWN claim. The
			// reservation is withdrawn and no clone is ever submitted.
			_, err := NewCapacityAdapter(db, manager, 3900).Create(ctx, request)
			if !errors.Is(err, ErrCapacityPreflightUnavailable) || errors.Is(err, capacity.ErrUnknown) || errors.Is(err, ErrCapacityUnknown) {
				t.Fatalf("unproven inventory=%v", err)
			}
			if _, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) || mutations != 0 {
				t.Fatalf("reservation kept: err=%v mutations=%d", err, mutations)
			}
			db = p18Reopen(t, db, path)
			// A later dispatch repeats the read and, still unproven, still
			// submits nothing.
			if _, err := NewCapacityAdapter(db, manager, 3900).Create(ctx, request); !errors.Is(err, ErrCapacityPreflightUnavailable) {
				t.Fatalf("recovery=%v", err)
			}
			if _, err := db.GetCapacityClaim(ctx, task.ID, attempt.ID); !errors.Is(err, store.ErrCapacityClaimNotFound) || reads != 2 || mutations != 0 {
				t.Fatalf("recovery: err=%v reads=%d mutations=%d", err, reads, mutations)
			}
		})
	}
}

// An incomplete/ambiguous Pod list must not complete DRAIN and authorize the
// subsequent STOP/DESTROY. Recovery must retain the same unresolved occurrence.
func TestUnprovenPodListKeepsReleaseIntentAndClaimAcrossReopen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"empty", ""}, {"null", "null"}, {"missing_items", `{}`}, {"null_items", `{"kind":"PodList","apiVersion":"v1","items":null}`},
		{"duplicate", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","namespace":"default","uid":"uid"},"status":{"phase":"Running"}}],"items":[]}`},
		{"unicode_alias", `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","namespace":"default","uid":"uid"},"status":{"phase":"Running"}}],"itemſ":[]}`},
		// R2-B1: an item that explicitly names another kind or API version is
		// not a Pod, with or without a DaemonSet exemption.
		{"foreign_item_kind", `{"kind":"PodList","apiVersion":"v1","items":[{"kind":"Node","apiVersion":"v1","metadata":{"name":"pod","namespace":"default","uid":"uid"},"status":{"phase":"Running"}}]}`},
		{"foreign_item_version", `{"kind":"PodList","apiVersion":"v1","items":[{"kind":"Pod","apiVersion":"batch/v1","metadata":{"name":"pod","namespace":"default","uid":"uid"},"status":{"phase":"Running"}}]}`},
		{"foreign_item_daemonset", `{"kind":"PodList","apiVersion":"v1","items":[{"kind":"Node","apiVersion":"v1","metadata":{"name":"pod","namespace":"default","uid":"uid","ownerReferences":[{"kind":"DaemonSet","name":"ds","uid":"ds-uid"}]},"status":{"phase":"Running"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, path, task, attempt := p18Fixture(t)
			manager := capacity.NewManager(&adapterRuntime{}, capacity.VMIDRange{Min: 3000, Max: 3899})
			config := CapacityAdapterConfig{TemplateVMID: 3900, Priority: 1, ReleaseOperations: &adapterReleaseOps{}}
			claim, err := NewCapacityAdapterWithConfig(db, manager, config).Create(context.Background(), ClaimRequest{TaskID: task.ID, AttemptID: attempt.ID})
			if err != nil {
				t.Fatal(err)
			}
			patches, deletes := 0, 0
			runtime := k3s.NewKubernetesRuntime(k3s.KubernetesConfig{BaseURL: "https://example.invalid", Namespace: "codex", Token: "synthetic", WorkerImage: "worker", ServiceAccount: "worker", HTTPClient: &http.Client{Transport: syntheticTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPatch {
					patches++
					return syntheticReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"`+claim.KubeNode+`"},"spec":{"unschedulable":true}}`)
				}
				if r.Method != http.MethodGet {
					deletes++
					return syntheticReply(500, `{}`)
				}
				return syntheticReply(200, tc.body)
			})}})
			ops := &podDrainOps{runtime: runtime}
			config.ReleaseOperations = ops
			ctx := context.Background()
			err = NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim)
			progress, perr := db.GetReleaseProgress(ctx, task.ID, attempt.ID)
			handle, herr := db.GetExecutionHandle(ctx, attempt.ID)
			reserved, cerr := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
			if err == nil || perr != nil || herr != nil || cerr != nil || progress.Step != store.ReleaseStepDrain || progress.State != store.ReleaseStateUnknown || len(ops.order) != 1 || ops.order[0] != "cordon" || deletes != 0 {
				t.Fatalf("unproven list advanced release: err=%v progress=%+v/%v handle=%v claim=%v successors=%v deletes=%d", err, progress, perr, herr, cerr, ops.order, deletes)
			}
			db = p18Reopen(t, db, path)
			if err := NewCapacityAdapterWithConfig(db, manager, config).Release(ctx, claim); !errors.Is(err, ErrCapacityReleaseUnsafe) {
				t.Fatalf("recovery=%v", err)
			}
			after, _ := db.GetReleaseProgress(ctx, task.ID, attempt.ID)
			afterHandle, _ := db.GetExecutionHandle(ctx, attempt.ID)
			afterClaim, _ := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
			if after != progress || afterHandle != handle || afterClaim != reserved || patches != 1 || deletes != 0 {
				t.Fatalf("recovery changed intent or submitted: progress=%+v patches=%d deletes=%d", after, patches, deletes)
			}
		})
	}
}
