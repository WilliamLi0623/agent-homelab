package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestReplacementCutoverFinalizesOnlySettledEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "replacement.sqlite"))
	t.Cleanup(func() { _ = s.Close() })

	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatal(err)
	}
	cur := issueReplacementThroughDestroyRequest(t, s, "binding-1", "gen-2", 4005, "pool:subvol-4005-disk-0")
	if cur.Phase != ReplacementDestroyRequested || cur.TargetWorkspaceVolumeID != "pool:subvol-4005-disk-0" || cur.State != "INTENT" {
		t.Fatalf("replacement after move/attach settlement = %+v; want destroy_requested with moved volume", cur)
	}

	op, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementDestroyRequested, Kind: "destroy", TaskExpectation: fixtureReplacementExpectation(cur, "destroy", 3900)})
	if err != nil {
		t.Fatal(err)
	}
	upid := replacementUPID(op.OpKind, op.OpTargetVMID)
	op, err = s.RecordReplacementTaskUPID(ctx, "binding-1", "gen-2", op.OpID, upid, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	completedEvidence, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: op, OpID: op.OpID, Evidence: fixtureReplacementEvidence(t, op, "destroy", upid), Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if completedEvidence.State != "COMPLETE" {
		t.Fatalf("settled destroy = %+v; want COMPLETE", completedEvidence)
	}

	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); err != nil {
		t.Fatalf("finalize settled replacement: %v", err)
	}
	binding, err := s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil || binding.State != "CREATING" || binding.PendingOperation != "create" || binding.VMID != 4005 || binding.Generation != "gen-2" {
		t.Fatalf("binding after finalization = %+v, %v", binding, err)
	}
	var workspace string
	if err := s.db.QueryRowContext(ctx, `SELECT workspace_volume_id FROM sessions WHERE id = 'session-1'`).Scan(&workspace); err != nil || workspace != "pool:subvol-4005-disk-0" {
		t.Fatalf("Session workspace after finalization = %q, %v", workspace, err)
	}
	history, err := s.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
	if err != nil || len(history) != 1 || history[0].Generation != "gen-1" || history[0].VMID != 4002 {
		t.Fatalf("archived source generation = %+v, %v", history, err)
	}
}

func TestReplacementCutoverRejectsOpenOrFailedDestroy(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"open", "failed"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "replacement.sqlite"))
			t.Cleanup(func() { _ = s.Close() })
			if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
				t.Fatal(err)
			}
			cur := issueReplacementThroughDestroyRequest(t, s, "binding-1", "gen-2", 4005, "pool:subvol-4005-disk-0")
			op, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementDestroyRequested, Kind: "destroy", TaskExpectation: fixtureReplacementExpectation(cur, "destroy", 3900)})
			if err != nil {
				t.Fatal(err)
			}
			if outcome == "failed" {
				upid := replacementUPID(op.OpKind, op.OpTargetVMID)
				op, err = s.RecordReplacementTaskUPID(ctx, "binding-1", "gen-2", op.OpID, upid, time.Now().UTC())
				if err != nil {
					t.Fatal(err)
				}
				failed, err := TaskEvidence(*fixtureReplacementExpectation(op, "destroy", 3900), upid, "node", "vzdestroy", "4002", "root@pam!unit", "stopped", "task failed")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
					Expect: op, OpID: op.OpID, Evidence: failed, Now: time.Now().UTC(),
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
				t.Fatalf("Complete without successful closed destroy evidence = %v; want conflict", err)
			}
			binding, err := s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
			if err != nil || binding.Generation != "gen-1" || binding.VMID != 4002 || binding.State != "REPLACING" {
				t.Fatalf("binding after rejected finalization = %+v, %v", binding, err)
			}
			history, err := s.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
			if err != nil || len(history) != 0 {
				t.Fatalf("history after rejected finalization = %+v, %v", history, err)
			}
		})
	}
}

func TestReplacementCutoverRollsBackWhenSessionWorkspaceChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "replacement.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatal(err)
	}
	cur := issueReplacementThroughDestroyRequest(t, s, "binding-1", "gen-2", 4005, "pool:subvol-4005-disk-0")
	op, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementDestroyRequested, Kind: "destroy", TaskExpectation: fixtureReplacementExpectation(cur, "destroy", 3900)})
	if err != nil {
		t.Fatal(err)
	}
	upid := replacementUPID(op.OpKind, op.OpTargetVMID)
	op, err = s.RecordReplacementTaskUPID(ctx, "binding-1", "gen-2", op.OpID, upid, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: op, OpID: op.OpID, Evidence: fixtureReplacementEvidence(t, op, "destroy", upid), Now: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DiscardSessionWorkspaceVolume(ctx, "session-1", "pool:subvol-4002-disk-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); !errors.Is(err, ErrSessionRuntimeBindingConflict) {
		t.Fatalf("finalize after source workspace changed = %v; want conflict", err)
	}
	binding, err := s.GetSessionRuntimeBinding(ctx, "session-1", "epoch-1")
	if err != nil || binding.Generation != "gen-1" || binding.VMID != 4002 || binding.State != "REPLACING" {
		t.Fatalf("binding after rolled-back finalization = %+v, %v", binding, err)
	}
	session, err := s.GetSession(ctx, "session-1")
	if err != nil || session.WorkspaceVolumeID != "" {
		t.Fatalf("Session workspace after rolled-back finalization = %q, %v", session.WorkspaceVolumeID, err)
	}
	history, err := s.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
	if err != nil || len(history) != 0 {
		t.Fatalf("history after rolled-back finalization = %+v, %v", history, err)
	}
}

func TestReplacementCutoverRejectsQuarantinedBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "replacement.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatal(err)
	}
	issueReplacementThroughDestroyRequest(t, s, "binding-1", "gen-2", 4005, "pool:subvol-4005-disk-0")
	settleReplacementDestroy(t, s, "binding-1", "gen-2")
	if _, err := s.db.ExecContext(ctx, `UPDATE session_runtime_bindings SET revision = revision + 1, foreign_write = 1 WHERE id = 'binding-1'`); err != nil {
		t.Fatalf("quarantine binding fixture: %v", err)
	}
	if err := s.CompleteSessionRuntimeReplacement(ctx, "binding-1", "gen-1", "gen-2", time.Now().UTC()); !errors.Is(err, ErrIssuanceQuarantined) {
		t.Fatalf("finalize quarantined binding = %v; want quarantine error", err)
	}
	history, err := s.ListSessionRuntimeBindingHistory(ctx, "session-1", "epoch-1")
	if err != nil || len(history) != 0 {
		t.Fatalf("history after quarantined finalization = %+v, %v", history, err)
	}
}

func TestReplacementHandoffSettlesMovedWorkspaceAtomically(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newStoppedReplacementStore(t, filepath.Join(t.TempDir(), "replacement.sqlite"))
	t.Cleanup(func() { _ = s.Close() })
	if err := s.BeginSessionRuntimeReplacement(ctx, replacementIntent("gen-1", "gen-2")); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveSessionRuntimeReplacementTarget(ctx, "binding-1", "gen-2", 4005, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	cur, err := s.ReadReplacementTuple(ctx, "binding-1", "gen-2")
	if err != nil {
		t.Fatal(err)
	}
	clone, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementCloneRequested, Kind: "clone", TaskExpectation: fixtureReplacementExpectation(cur, "clone", 3900)})
	if err != nil {
		t.Fatal(err)
	}
	cloneUPID := replacementUPID(clone.OpKind, clone.OpTargetVMID)
	clone, err = s.RecordReplacementTaskUPID(ctx, "binding-1", "gen-2", clone.OpID, cloneUPID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cur, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{Expect: clone, OpID: clone.OpID, Evidence: fixtureReplacementEvidence(t, clone, "clone", cloneUPID)})
	if err != nil {
		t.Fatal(err)
	}
	config, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementCloneRequested, Kind: "config", TaskExpectation: fixtureReplacementExpectation(cur, "config", 3900)})
	if err != nil {
		t.Fatal(err)
	}
	cur, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{Expect: config, OpID: config.OpID, Evidence: Evidence{Kind: "S0", Outcome: "succeeded"}})
	if err != nil {
		t.Fatal(err)
	}
	move, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementMoveRequested, Kind: "move", TaskExpectation: fixtureReplacementExpectation(cur, "move", 3900, "pool:subvol-4002-disk-1")})
	if err != nil {
		t.Fatal(err)
	}
	moveUPID := replacementMoveUPID(move.VMID, move.OpTargetVMID)
	move, err = s.RecordReplacementTaskUPID(ctx, "binding-1", "gen-2", move.OpID, moveUPID, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	badVolume := HandoffReplacementInput{
		Settle: SettleReplacementInput{Expect: move, OpID: move.OpID, Evidence: fixtureReplacementEvidence(t, move, "move", moveUPID, "pool:subvol-4002-disk-1"), NewPhase: ReplacementDestroyRequested, TargetWorkspaceVolumeID: "local:bad"},
		Next:   OpenReplacementIssuanceInput{Kind: "destroy", NewPhase: ReplacementDestroyRequested},
	}
	if _, err := s.HandoffReplacementIssuance(ctx, badVolume); !errors.Is(err, ErrIssuanceInvalid) {
		t.Fatalf("handoff with non-pool workspace = %v; want invalid", err)
	}
	handoff, err := s.HandoffReplacementIssuance(ctx, HandoffReplacementInput{
		Settle: SettleReplacementInput{Expect: move, OpID: move.OpID, Evidence: fixtureReplacementEvidence(t, move, "move", moveUPID, "pool:subvol-4002-disk-1"), NewPhase: ReplacementDestroyRequested, TargetWorkspaceVolumeID: "pool:subvol-4005-disk-0"},
		Next:   OpenReplacementIssuanceInput{Kind: "destroy", NewPhase: ReplacementDestroyRequested, TaskExpectation: fixtureReplacementExpectation(move, "destroy", 3900)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if handoff.Phase != ReplacementDestroyRequested || handoff.OpKind != "destroy" || handoff.TargetWorkspaceVolumeID != "pool:subvol-4005-disk-0" {
		t.Fatalf("handoff tuple = %+v; want destroy issuance and settled target workspace", handoff)
	}
	stored, err := s.ReadReplacementTuple(ctx, "binding-1", "gen-2")
	if err != nil || stored.TargetWorkspaceVolumeID != "pool:subvol-4005-disk-0" || stored.OpKind != "destroy" {
		t.Fatalf("stored handoff tuple = %+v, %v", stored, err)
	}
}

func issueReplacementThroughDestroyRequest(t *testing.T, s *Store, bindingID, targetGeneration string, targetVMID int, targetWorkspace string) ReplacementTuple {
	t.Helper()
	ctx := context.Background()
	cur, err := s.ReadReplacementTuple(ctx, bindingID, targetGeneration)
	if err != nil {
		t.Fatal(err)
	}
	if cur.TargetVMID == 0 {
		if err := s.ReserveSessionRuntimeReplacementTarget(ctx, bindingID, targetGeneration, targetVMID, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		cur, err = s.ReadReplacementTuple(ctx, bindingID, targetGeneration)
		if err != nil {
			t.Fatal(err)
		}
	} else if cur.TargetVMID != targetVMID {
		t.Fatalf("reserved replacement target VMID = %d, want %d", cur.TargetVMID, targetVMID)
	}
	steps := []struct {
		phase, kind, evidence, nextPhase, workspace string
	}{
		{ReplacementCloneRequested, "clone", "S1", "", ""},
		{ReplacementCloneRequested, "config", "S0", "", ""},
		{ReplacementMoveRequested, "move", "S1", ReplacementMoveRequested, ""},
		{ReplacementMoveRequested, "attach", "S0", ReplacementDestroyRequested, targetWorkspace},
	}
	for _, step := range steps {
		moveVolume := ""
		if step.kind == "move" {
			// The move expectation volume is the replacement row's workspace
			// volume, read back so the fixture cannot guess it.
			if err := s.db.QueryRowContext(ctx, `SELECT workspace_volume_id FROM session_runtime_replacements WHERE runtime_binding_id=? AND target_generation=?`, bindingID, targetGeneration).Scan(&moveVolume); err != nil {
				t.Fatalf("read replacement workspace volume: %v", err)
			}
		}
		opened, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: step.phase, Kind: step.kind, TaskExpectation: fixtureReplacementExpectation(cur, step.kind, 3900, moveVolume)})
		if err != nil {
			t.Fatalf("open replacement %s: %v", step.kind, err)
		}
		var evidence Evidence
		if step.evidence == "S1" {
			upid := replacementUPID(opened.OpKind, opened.OpTargetVMID)
			if step.kind == "move" {
				upid = replacementMoveUPID(opened.VMID, opened.OpTargetVMID)
			}
			opened, err = s.RecordReplacementTaskUPID(ctx, bindingID, targetGeneration, opened.OpID, upid, time.Now().UTC())
			if err != nil {
				t.Fatalf("record replacement %s UPID: %v", step.kind, err)
			}
			evidence = fixtureReplacementEvidence(t, opened, step.kind, upid, moveVolume)
		} else {
			evidence = Evidence{Kind: "S0", Outcome: "succeeded"}
		}
		cur, err = s.SettleReplacementIssuance(ctx, SettleReplacementInput{
			Expect: opened, OpID: opened.OpID, Evidence: evidence, NewPhase: step.nextPhase,
			TargetWorkspaceVolumeID: step.workspace, Now: time.Now().UTC(),
		})
		if err != nil {
			t.Fatalf("settle replacement %s: %v", step.kind, err)
		}
	}
	return cur
}

func settleReplacementDestroy(t *testing.T, s *Store, bindingID, targetGeneration string) {
	t.Helper()
	ctx := context.Background()
	cur, err := s.ReadReplacementTuple(ctx, bindingID, targetGeneration)
	if err != nil {
		t.Fatal(err)
	}
	op, err := s.OpenReplacementIssuance(ctx, OpenReplacementIssuanceInput{Expect: cur, NewPhase: ReplacementDestroyRequested, Kind: "destroy", TaskExpectation: fixtureReplacementExpectation(cur, "destroy", 3900)})
	if err != nil {
		t.Fatalf("open replacement destroy: %v", err)
	}
	upid := replacementUPID(op.OpKind, op.OpTargetVMID)
	op, err = s.RecordReplacementTaskUPID(ctx, bindingID, targetGeneration, op.OpID, upid, time.Now().UTC())
	if err != nil {
		t.Fatalf("record replacement destroy UPID: %v", err)
	}
	if _, err := s.SettleReplacementIssuance(ctx, SettleReplacementInput{
		Expect: op, OpID: op.OpID, Evidence: fixtureReplacementEvidence(t, op, "destroy", upid), Now: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("settle replacement destroy: %v", err)
	}
}

func replacementUPID(kind string, vmid int) string {
	taskID := fmt.Sprint(vmid)
	switch kind {
	case "clone":
		// Replacement clone tasks are issued against the source template.
		taskID, kind = "3900", "vzclone"
	case "destroy":
		kind = "vzdestroy"
	case "move":
		kind = "move_volume"
	}
	// Ledger-unique pid segment: the schema-17 settlement ledger refuses any
	// UPID that already settled, so each fixture issuance in one database
	// records its own task instance.
	return fmt.Sprintf("UPID:node:%X:1:1:%s:%s:root@pam!unit:", fixtureUPIDSeq.Add(1), kind, taskID)
}

// replacementMoveUPID renders the recorded task identifier for a fixture
// move issuance: PVE move tasks carry the composite source-key>target-key
// identity, matching the move expectation.
func replacementMoveUPID(sourceVMID, targetVMID int) string {
	return fmt.Sprintf("UPID:node:%X:1:1:move_volume:%d-mp0>%d-mp0:root@pam!unit:", fixtureUPIDSeq.Add(1), sourceVMID, targetVMID)
}
