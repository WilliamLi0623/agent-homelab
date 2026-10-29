package sessionruntime

import (
	"context"
	"fmt"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// Requested continuation may claim only a new issuance proved never sent by
// the exact ledger chain. Reconcile never calls this method.
func (m *Manager) continueReplacementPhase(ctx context.Context, binding store.SessionRuntimeBinding, intent store.SessionRuntimeReplacement) (store.SessionRuntimeBinding, error) {
	for {
		tuple, err := m.store.ReadReplacementTuple(ctx, binding.ID, intent.TargetGeneration)
		if err != nil {
			return binding, err
		}
		if tuple.OpID != "" {
			return binding, fmt.Errorf("existing replacement issuance must be reconciled without resend: %w", ErrReconciliationNeeded)
		}
		target := replacementTargetBinding(binding, intent)
		if tuple.Phase == store.ReplacementMoveRequested {
			kind := "move"
			moved, err := m.store.ReplacementKindSucceeded(ctx, tuple, "move")
			if err != nil {
				return binding, err
			}
			volume := intent.WorkspaceVolumeID
			if moved {
				kind = "attach"
				status, v, err := m.observeReplacementMove(ctx, binding, target, intent)
				if err != nil {
					return binding, err
				}
				if status != moveNeedsAttach {
					return binding, ErrReconciliationNeeded
				}
				volume = v
			}
			if state, err := m.runtime.Observe(ctx, binding.VMID); err != nil || state != RuntimeStopped {
				return binding, ErrReconciliationNeeded
			}
			if err := m.runtime.VerifyIdentity(ctx, binding); err != nil {
				return binding, err
			}
			if !moved {
				if err := m.observeReplacementClone(ctx, target); err != nil {
					return binding, err
				}
			} else {
				if err := m.runtime.VerifyIdentity(ctx, target); err != nil {
					return binding, err
				}
				if err := m.runtime.VerifyIsolated(ctx, target.VMID); err != nil {
					return binding, err
				}
			}
			request := MutationRequest{Kind: kind, VMID: target.VMID, SourceVMID: binding.VMID, TargetVMID: target.VMID, VolumeID: volume}
			opened, plan, err := m.openReplacement(ctx, tuple, request)
			if err != nil {
				return binding, fmt.Errorf("no never-sent %s claim: %v: %w", kind, err, ErrReconciliationNeeded)
			}
			opened, evidence, err := m.submitReplacement(ctx, opened, plan)
			if err != nil {
				return binding, err
			}
			if evidence.Outcome != "succeeded" {
				_, err = m.settleReplacement(ctx, opened, evidence, tuple.Phase, "", false)
				if err != nil {
					return binding, err
				}
				return binding, ErrReconciliationNeeded
			}
			next := store.ReplacementMoveRequested
			nextVolume := ""
			if kind == "move" {
				status, v, err := m.observeReplacementMove(ctx, binding, target, intent)
				if err != nil {
					return binding, err
				}
				if status == moveComplete {
					next, nextVolume = store.ReplacementDestroyRequested, v
				} else if status != moveNeedsAttach {
					return binding, ErrReconciliationNeeded
				}
			} else {
				// The definite attach receipt persists before any readback: a later
				// failure leaves destroy provably unsent for explicit continuation.
				// Verification below still precedes destroy.
				opened, err = m.settleReplacement(ctx, opened, evidence, store.ReplacementDestroyRequested, volume, false)
				if err != nil {
					return binding, err
				}
				mounted, err := m.runtime.WorkspaceVolume(ctx, target.VMID)
				if err != nil || mounted != volume {
					return binding, ErrReconciliationNeeded
				}
				refs, err := m.runtime.WorkspaceReferences(ctx, target.VMID)
				if err != nil || len(refs) != 1 {
					return binding, ErrReconciliationNeeded
				}
				next, nextVolume = store.ReplacementDestroyRequested, volume
			}
			if kind == "move" {
				if _, err := m.settleReplacement(ctx, opened, evidence, next, nextVolume, false); err != nil {
					return binding, err
				}
			}
			intent.Phase, intent.TargetWorkspaceVolumeID = next, nextVolume
			continue
		}
		if tuple.Phase != store.ReplacementDestroyRequested {
			return binding, ErrReconciliationNeeded
		}
		if err := m.observeReplacementDestroyedPreflight(ctx, binding, target, tuple.TargetWorkspaceVolumeID); err != nil {
			return binding, err
		}
		opened, plan, err := m.openReplacement(ctx, tuple, MutationRequest{Kind: "destroy"})
		if err != nil {
			return binding, fmt.Errorf("no never-sent destroy claim: %v: %w", err, ErrReconciliationNeeded)
		}
		opened, evidence, err := m.submitReplacement(ctx, opened, plan)
		if err != nil {
			return binding, err
		}
		if evidence.Outcome != "succeeded" {
			_, err = m.settleReplacement(ctx, opened, evidence, tuple.Phase, "", false)
			if err != nil {
				return binding, err
			}
			return binding, ErrReconciliationNeeded
		}
		intent.TargetWorkspaceVolumeID = tuple.TargetWorkspaceVolumeID
		if err := m.observeReplacementDestroyed(ctx, binding, target, intent); err != nil {
			return binding, err
		}
		completed, err := m.settleReplacement(ctx, opened, evidence, tuple.Phase, "", true)
		if err != nil {
			return binding, err
		}
		if err := m.completeReplacement(ctx, binding.ID, intent.SourceGeneration, intent.TargetGeneration, m.clock()); err != nil {
			return binding, err
		}
		op, err := m.store.SuccessfulReplacementConfigOp(ctx, completed)
		if err != nil {
			return binding, err
		}
		return m.startReplacedGeneration(ctx, binding, completed, op)
	}
}
