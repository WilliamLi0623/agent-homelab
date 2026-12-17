package orchestrator

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/capacity"
	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type readinessRuntime struct {
	adapterRuntime
	observed    capacity.Node
	observeErr  error
	identityErr error
	verified    capacity.Node
}

func (r *readinessRuntime) Observe(context.Context, int) (capacity.Node, error) {
	return r.observed, r.observeErr
}

// observeOnlyRuntime reports the owned worker RUNNING but offers no identity
// verifier: it embeds only the capacity.Runtime method set.
type observeOnlyRuntime struct {
	capacity.Runtime
	observed capacity.Node
}

func (r observeOnlyRuntime) Observe(context.Context, int) (capacity.Node, error) {
	return r.observed, nil
}

func (r *readinessRuntime) VerifyIdentity(_ context.Context, expected capacity.Node) error {
	r.verified = expected
	return r.identityErr
}

// A durable reservation alone must never authorize a Job, a clone replay, or
// a start replay. Only an owned RUNNING observation may reuse an existing claim.
func TestExistingCapacityClaimRequiresOwnedRunningWorkerAcrossReopen(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"absent", "stopped", "unknown", "foreign_vmid", "missing_vmid", "foreign_name", "missing_name", "foreign_owner", "uncertain_owner", "unreadable", "no_verifier", "owned_running", "owned_running_reserved"} {
		t.Run(name, func(t *testing.T) {
			db, path, task, attempt := p18Fixture(t)
			ctx := context.Background()
			before, _, err := db.ClaimCapacity(ctx, store.CapacityClaimRequest{TaskID: task.ID, AttemptID: attempt.ID, Generation: deterministicGeneration(task.ID, attempt.ID), Priority: 1})
			if err != nil {
				t.Fatal(err)
			}
			if name != "owned_running_reserved" {
				// Drive the reservation through the admitted provisioning
				// phases to its durable READY checkpoint.
				if err := db.BeginCapacityMutation(ctx, task.ID, attempt.ID, "CLONE"); err != nil {
					t.Fatal(err)
				}
				if err := db.RecordCapacityMutation(ctx, task.ID, attempt.ID, "CLONE", "CLONED"); err != nil {
					t.Fatal(err)
				}
				if err := db.BeginCapacityMutation(ctx, task.ID, attempt.ID, "START"); err != nil {
					t.Fatal(err)
				}
				if err := db.RecordCapacityMutation(ctx, task.ID, attempt.ID, "START", "READY"); err != nil {
					t.Fatal(err)
				}
				if before, err = db.GetCapacityClaim(ctx, task.ID, attempt.ID); err != nil || before.State != store.CapacityClaimed {
					t.Fatal("fixture did not reach READY", before, err)
				}
			}
			db = p18Reopen(t, db, path)
			hostname, err := capacity.DynamicHostname(before.VMID, before.Generation)
			if err != nil {
				t.Fatal(err)
			}
			runtime := &readinessRuntime{observed: capacity.Node{VMID: before.VMID, KubeNode: hostname, State: capacity.NodeRunning}}
			var external capacity.Runtime = runtime
			switch name {
			case "absent":
				runtime.observeErr = capacity.ErrNotFound
			case "stopped":
				runtime.observed.State = capacity.NodeStopped
			case "unknown":
				runtime.observed.State = capacity.NodeUnknown
			case "foreign_vmid":
				runtime.observed.VMID++
			case "missing_vmid":
				runtime.observed.VMID = 0
			case "foreign_name":
				runtime.observed.KubeNode = "foreign-worker"
			case "missing_name":
				runtime.observed.KubeNode = ""
			case "foreign_owner":
				runtime.identityErr = capacity.ErrIdentityInvalid
			case "uncertain_owner":
				runtime.identityErr = capacity.ErrUnknown
			case "unreadable":
				runtime.observeErr = errors.New("status unavailable")
			case "no_verifier":
				// Everything else would admit the claim; only the verifier is missing.
				external = observeOnlyRuntime{Runtime: &runtime.adapterRuntime, observed: runtime.observed}
				if _, ok := external.(interface {
					VerifyIdentity(context.Context, capacity.Node) error
				}); ok {
					t.Fatal("no_verifier fixture still implements VerifyIdentity")
				}
			}
			kubernetes := &p18Runtime{}
			adapter := NewCapacityAdapter(db, capacity.NewManager(external, capacity.VMIDRange{Min: 3000, Max: 3899}), 3900)
			_, err = New(adapter, k3s.New(kubernetes, db)).Dispatch(ctx, p18Request(task, attempt))
			if name == "owned_running" {
				if err != nil || kubernetes.created != 1 {
					t.Fatalf("owned worker dispatch: err=%v Jobs=%d", err, kubernetes.created)
				}
				if runtime.verified.VMID != before.VMID || runtime.verified.Generation != before.Generation || runtime.verified.TaskID != before.TaskID || runtime.verified.AttemptID != before.AttemptID || runtime.verified.KubeNode != hostname {
					t.Fatalf("verified wrong ownership: %+v claim=%+v", runtime.verified, before)
				}
			} else if !errors.Is(err, ErrCapacityLedgerReconciliation) || kubernetes.created != 0 {
				// owned_running_reserved: a running worker next to a claim whose
				// admission never left RESERVED is not durable readiness.
				t.Fatalf("unproven worker admitted: err=%v Jobs=%d", err, kubernetes.created)
			}
			if runtime.createCalls != 0 || runtime.startCalls != 0 || runtime.destroyCalls != 0 {
				t.Fatalf("replayed worker mutation: %+v", runtime.adapterRuntime)
			}
			after, claimErr := db.GetCapacityClaim(ctx, task.ID, attempt.ID)
			if claimErr != nil || after != before {
				t.Fatalf("reservation changed: before=%+v after=%+v err=%v", before, after, claimErr)
			}
		})
	}
}
