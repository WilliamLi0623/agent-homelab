//go:build linux

package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type verifiedFixture struct {
	db        *Store
	spec      workerprotocol.Spec
	sealed    workerprotocol.SealedResult
	reference string
}

// Use actual self-contained Git bytes and independent custody, including for
// conflict cases: an invalid receipt must not mask the metadata decision path.
func newVerifiedFixture(t *testing.T, retain bool) verifiedFixture {
	t.Helper()
	return newCustodyFixture(t, retain, true)
}

func newCustodyFixture(t *testing.T, retain, record bool) verifiedFixture {
	t.Helper()
	db, spec := protocolFixture(t)
	repo := t.TempDir()
	git := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command("/usr/bin/git", args...)
		cmd.Dir = repo
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + repo, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("synthetic Git: %v: %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("", "init", "--bare", "--template=")
	tree := git("", "mktree")
	spec.BaseCommit = git("", "commit-tree", tree, "-m", "base")
	result := git("", "commit-tree", tree, "-p", spec.BaseCommit, "-m", "result")
	git("", "update-ref", spec.Branch, result)
	path := filepath.Join(repo, "fixture.bundle")
	git("", "bundle", "create", path, spec.Branch)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	turn := startProtocol(t, db, spec)
	r := successReceipt(turn)
	r.CommitSHA = result
	ctx := context.Background()
	if err := db.SettleExecutionTurn(ctx, r); err != nil {
		t.Fatal(err)
	}
	seal, _, err := db.BeginExecutionSeal(ctx, spec.TaskID, spec.AttemptID, 1)
	if err != nil {
		t.Fatal(err)
	}
	sealed := workerprotocol.SealedResult{Version: 1, Binding: seal.Binding, Revision: 1, TurnID: seal.TurnID, SealID: seal.OperationID, State: workerprotocol.Succeeded, ValidationSHA256: spec.ValidationDigest(), Artifact: workerprotocol.Artifact{Base: spec.BaseCommit, Result: result, ObjectFormat: spec.ObjectFormat, Ref: spec.Branch, SHA256: workerprotocol.Hash(data), Size: int64(len(data))}}
	if err := db.SettleExecutionSeal(ctx, sealed); err != nil {
		t.Fatal(err)
	}
	f := verifiedFixture{db: db, spec: spec, sealed: sealed}
	if retain {
		root := t.TempDir()
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		custody, err := controllercustody.New(root, "/usr/bin/git", uint32(os.Geteuid()))
		if err != nil {
			t.Fatal(err)
		}
		receipt, err := custody.Retain(ctx, spec, sealed.Binding, sealed, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := receipt.ValidateFor(spec, sealed.Binding, 1); err != nil {
			t.Fatal(err)
		}
		f.reference = receipt.Reference
		if record {
			if err := db.RecordExecutionCustody(ctx, sealed, receipt.Reference); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

func (f verifiedFixture) complete() (CompletionRecord, error) {
	return f.db.RecordVerifiedCompletion(context.Background(), f.spec.TaskID, f.spec.AttemptID, f.spec.Branch, f.spec.ValidationCommand, f.sealed.Artifact.Result, f.reference)
}

func (f verifiedFixture) counts(t *testing.T) [3]int {
	t.Helper()
	var counts [3]int
	for i, query := range []string{
		`SELECT count(*) FROM git_refs WHERE attempt_id=?`,
		`SELECT count(*) FROM validation_results WHERE attempt_id=?`,
		`SELECT count(*) FROM task_events WHERE attempt_id=? AND event_type='attempt.completed'`,
	} {
		if err := f.db.db.QueryRow(query, f.spec.AttemptID).Scan(&counts[i]); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

func TestVerifiedCompletionExistingGitBindings(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"absent", "matching", "conflicting-commit", "conflicting-branch", "conflicting-remote-state", "duplicate-matching", "duplicate-conflicting", "foreign-task"} {
		t.Run(mode, func(t *testing.T) {
			f := newVerifiedFixture(t, true)
			branch, commit := f.spec.Branch, f.sealed.Artifact.Result
			if mode == "conflicting-commit" {
				commit = f.spec.BaseCommit
			}
			if mode == "conflicting-branch" {
				branch += "-foreign"
			}
			remote := "LOCAL"
			if mode == "conflicting-remote-state" {
				remote = "UNKNOWN"
			}
			if mode != "absent" {
				if _, _, err := f.db.RecordGitRef(context.Background(), f.spec.TaskID, f.spec.AttemptID, branch, commit, remote); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(mode, "duplicate-") {
				if mode == "duplicate-conflicting" {
					commit = f.spec.BaseCommit
				}
				if _, err := f.db.db.Exec(`INSERT INTO git_refs(id,task_id,attempt_id,branch,commit_sha,remote_state) VALUES('duplicate',?,?,?,?, 'LOCAL')`, f.spec.TaskID, f.spec.AttemptID, branch, commit); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "foreign-task" {
				if _, err := f.db.db.Exec(`UPDATE git_refs SET task_id='foreign-task' WHERE attempt_id=?`, f.spec.AttemptID); err != nil {
					t.Fatal(err)
				}
			}
			before := f.counts(t)
			_, err := f.complete()
			if mode != "absent" && mode != "matching" {
				if !errors.Is(err, ErrCompletionConflict) {
					t.Errorf("conflicting binding accepted: %v", err)
				}
				if after := f.counts(t); after != before {
					t.Errorf("refusal wrote metadata: before=%v after=%v", before, after)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.complete(); err != nil {
				t.Errorf("identical retry: %v", err)
			}
			if got := f.counts(t); got != [3]int{1, 1, 1} {
				t.Errorf("completion counts=%v", got)
			}
			ref, err := f.db.GetGitRef(context.Background(), f.spec.TaskID, f.spec.AttemptID)
			if err != nil || ref.Branch != f.spec.Branch || ref.CommitSHA != f.sealed.Artifact.Result {
				t.Errorf("wrong public binding: %+v %v", ref, err)
			}
		})
	}
}

func TestVerifiedCompletionRefusesPartialOrAmbiguousTransaction(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"validation-and-ref", "validation-only", "event-only", "duplicate-event", "foreign-event", "complete"} {
		t.Run(mode, func(t *testing.T) {
			f := newVerifiedFixture(t, true)
			if mode == "validation-and-ref" || mode == "validation-only" {
				v := ValidationResult{ID: "completion-" + f.spec.AttemptID, AttemptID: f.spec.AttemptID, Command: protocolDisplayCommand(f.spec.ValidationCommand), State: "PASSED", OutputRef: f.reference, CreatedAt: time.Now().UTC()}
				if _, err := f.db.RecordValidationResult(context.Background(), v, ""); err != nil {
					t.Fatal(err)
				}
				if mode == "validation-and-ref" {
					if _, _, err := f.db.RecordGitRef(context.Background(), f.spec.TaskID, f.spec.AttemptID, f.spec.Branch, f.sealed.Artifact.Result, "LOCAL"); err != nil {
						t.Fatal(err)
					}
				}
			} else if mode != "event-only" {
				if _, err := f.complete(); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "duplicate-event" || mode == "event-only" {
				payload, _ := json.Marshal(map[string]string{"state": "PASSED", "branch": f.spec.Branch, "commit_sha": f.sealed.Artifact.Result, "custody_ref": f.reference})
				if _, err := f.db.db.Exec(`INSERT INTO task_events(id,task_id,attempt_id,event_type,payload_json,created_at) VALUES('extra-event',?,?,'attempt.completed',?,?)`, f.spec.TaskID, f.spec.AttemptID, string(payload), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "foreign-event" {
				if _, err := f.db.db.Exec(`UPDATE task_events SET task_id='foreign-task' WHERE attempt_id=? AND event_type='attempt.completed'`, f.spec.AttemptID); err != nil {
					t.Fatal(err)
				}
			}
			before := f.counts(t)
			_, err := f.complete()
			if mode == "complete" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrCompletionConflict) {
				t.Errorf("partial or ambiguous completion accepted: %v", err)
			}
			if got := f.counts(t); got != before {
				t.Errorf("completion mutated prior records: %v -> %v", before, got)
			}
		})
	}
}

func TestVerifiedCompletionWaitsForCompetingGitWriter(t *testing.T) {
	t.Parallel()
	for _, matching := range []bool{false, true} {
		t.Run(map[bool]string{false: "conflicting", true: "matching"}[matching], func(t *testing.T) {
			f := newVerifiedFixture(t, true)
			var sequence int
			var name, path string
			if err := f.db.db.QueryRow(`PRAGMA database_list`).Scan(&sequence, &name, &path); err != nil {
				t.Fatal(err)
			}
			other, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			conn, finish, err := other.beginImmediate(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer finish(false)
			commit := f.spec.BaseCommit
			if matching {
				commit = f.sealed.Artifact.Result
			}
			if _, err := conn.ExecContext(context.Background(), `INSERT INTO git_refs(id,task_id,attempt_id,branch,commit_sha,remote_state) VALUES('competing',?,?,?,?,'LOCAL')`, f.spec.TaskID, f.spec.AttemptID, f.spec.Branch, commit); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := f.complete(); done <- err }()
			select {
			case err := <-done:
				t.Fatalf("did not wait for writer: %v", err)
			case <-time.After(200 * time.Millisecond):
			}
			if err := finish(true); err != nil {
				t.Fatal(err)
			}
			err = <-done
			want := [3]int{1, 0, 0}
			if matching {
				want = [3]int{1, 1, 1}
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrCompletionConflict) {
				t.Errorf("competing binding not rejected: %v", err)
			}
			if got := f.counts(t); got != want {
				t.Errorf("counts=%v want=%v", got, want)
			}
		})
	}
}

func TestExecutionCustodyRejectsForeignLocator(t *testing.T) {
	t.Parallel()
	for _, retained := range []bool{false, true} {
		t.Run(map[bool]string{false: "unretained", true: "retained"}[retained], func(t *testing.T) {
			foreign := newVerifiedFixture(t, true)
			f := newVerifiedFixture(t, false)
			if retained {
				// A second genuinely retained target also must reject the other receipt.
				f = newCustodyFixture(t, true, false)
			}
			before, err := f.db.GetExecutionInput(context.Background(), f.spec.TaskID, f.spec.AttemptID)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.db.RecordExecutionCustody(context.Background(), f.sealed, foreign.reference); !errors.Is(err, ErrExecutionProtocolConflict) {
				t.Errorf("foreign receipt accepted: %v", err)
			}
			after, err := f.db.GetExecutionInput(context.Background(), f.spec.TaskID, f.spec.AttemptID)
			if err != nil || after.CustodyReference != before.CustodyReference || after.SealState != before.SealState {
				t.Errorf("refusal changed custody: %v", err)
			}
			f.reference = foreign.reference
			if _, err := f.complete(); err == nil {
				t.Error("foreign receipt completed target")
			}
		})
	}
}

func TestVerifiedCompletionRejectsStoredForeignLocator(t *testing.T) {
	t.Parallel()
	foreign := newVerifiedFixture(t, true)
	f := newVerifiedFixture(t, false)
	// Model an already-poisoned legacy row; the immutable-field guard remains enabled.
	if _, err := f.db.db.Exec(`UPDATE execution_inputs SET custody_ref=?,seal_state='CUSTODY_READY' WHERE attempt_id=?`, foreign.reference, f.spec.AttemptID); err != nil {
		t.Fatal(err)
	}
	f.reference = foreign.reference
	if _, err := f.complete(); err == nil {
		t.Error("stored foreign locator completed target")
	}
	if got := f.counts(t); got != [3]int{} {
		t.Errorf("foreign locator wrote completion: %v", got)
	}
}
