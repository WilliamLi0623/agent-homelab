//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func importCutGit(t *testing.T, binary, cut string) (string, string) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "commands")
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
	body := `operation=other
for arg in "$@"; do
 case "$arg" in verify|unbundle|update-ref|cat-file|merge-base|fsck|for-each-ref) operation="$arg";; esac
done
printf '%s\n' "$operation" >> ` + quote(log) + `
[ "$operation" != ` + quote(cut) + ` ] || exit 1
exec ` + quote(binary) + ` "$@"`
	return syntheticBinary(t, body), log
}

func TestRecoverInterruptedLocalImportPreservesEvidence(t *testing.T) {
	t.Parallel()
	binary, _, artifact, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, artifact)
	for _, cut := range []string{"verify", "unbundle", "update-ref"} {
		t.Run(cut, func(t *testing.T) {
			wrapper, log := importCutGit(t, binary, cut)
			s := fixtureStore(t, wrapper)
			if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
				t.Fatal("import cut not reached")
			}
			calls, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"verify": "verify\n", "unbundle": "verify\nunbundle\n", "update-ref": "verify\nunbundle\nupdate-ref\n"}[cut]
			if string(calls) != want {
				t.Fatalf("import call sequence=%q want=%q", calls, want)
			}
			key := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1))
			original := filepath.Join(key, "repo.pending")
			identity, err := os.Stat(original)
			if err != nil {
				t.Fatal(err)
			}
			before := snapshotFiles(t, original)
			restarted, err := New(s.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := restarted.Read(context.Background(), spec, binding, 1); err == nil {
				t.Fatal("Read certified incomplete import")
			}
			receipt, err := restarted.Recover(context.Background(), spec, binding, 1)
			if err != nil {
				t.Fatalf("complete retained bundle not recovered: %v", err)
			}
			if err := receipt.ValidateFor(spec, binding, 1); err != nil {
				t.Fatal(err)
			}
			var archived string
			entries, err := os.ReadDir(s.root)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 2 {
				t.Fatalf("partial import not charged separately: %d keys", len(entries))
			}
			for _, entry := range entries {
				candidate := filepath.Join(s.root, entry.Name(), "repo.pending")
				if info, err := os.Stat(candidate); err == nil && os.SameFile(identity, info) {
					archived = candidate
				}
			}
			if archived == "" || !reflect.DeepEqual(before, snapshotFiles(t, archived)) {
				t.Fatal("interrupted evidence overwritten")
			}
			got, err := restarted.Read(context.Background(), spec, binding, 1)
			if err != nil || got != receipt {
				t.Fatal("recovered receipt not independently readable", err)
			}
			retained, err := os.ReadFile(filepath.Join(key, "artifact.bundle"))
			if err != nil || !bytes.Equal(retained, data) {
				t.Fatal("retained bytes changed", err)
			}
			// Retain of settled custody reads it back without a second transfer.
			var reads atomic.Int32
			if got, err := restarted.Retain(context.Background(), spec, binding, sealed, countReader{bytes.NewReader(data), &reads}); err != nil || got != receipt || reads.Load() != 0 {
				t.Fatalf("recovery permitted a second transfer: err=%v reads=%d", err, reads.Load())
			}
		})
	}
}

func snapshotFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	if err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[rel] = info.Mode().String()
		if !info.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[rel] += ":" + digestBytes(data)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

// Audit finding 3: a key keeps at most one preserved interrupted import. The
// first is charged in its own archive slot; later ones never take another.
func TestInterruptedRecoveryReservesOnePreservedImportPerKey(t *testing.T) {
	t.Parallel()
	binary, _, artifact, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, artifact)
	for _, slots := range []int64{1, 3} {
		t.Run(map[int64]string{1: "no-spare-quota", 3: "repeated-cuts"}[slots], func(t *testing.T) {
			limits, err := limitsFor([]Limits{{MaxObjects: 128, MaxExpandedBytes: 1 << 20}})
			if err != nil {
				t.Fatal(err)
			}
			limits.QuotaBytes = slots * reservation(limits)
			wrapper, _ := importCutGit(t, binary, "unbundle")
			s := fixtureStore(t, wrapper, limits)
			if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
				t.Fatal("import cut not reached")
			}
			if slots == 1 {
				before := snapshotFiles(t, s.root)
				restarted, err := New(s.root, binary, uint32(os.Geteuid()), limits)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := restarted.Recover(context.Background(), spec, binding, 1); err == nil {
					t.Fatal("recovery bypassed quota")
				}
				if !reflect.DeepEqual(before, snapshotFiles(t, s.root)) {
					t.Fatal("exhausted recovery changed evidence")
				}
				return
			}
			var archived map[string]string
			for i := 0; i < 4; i++ {
				if _, err := s.Recover(context.Background(), spec, binding, 1); err == nil {
					t.Fatal("interrupted recovery certified")
				}
				entries, err := os.ReadDir(s.root)
				if err != nil || len(entries) != 2 {
					t.Fatalf("recovery charged more than one preserved import: keys=%d err=%v", len(entries), err)
				}
				archive := ""
				for _, entry := range entries {
					if entry.Name() != keyFor(binding.SpecSHA256, 1) {
						archive = filepath.Join(s.root, entry.Name())
					}
				}
				snapshot := snapshotFiles(t, archive)
				if archived == nil {
					archived = snapshot
				} else if !reflect.DeepEqual(archived, snapshot) {
					t.Fatal("preserved interrupted import changed")
				}
			}
			restarted, err := New(s.root, binary, uint32(os.Geteuid()), limits)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := restarted.Recover(context.Background(), spec, binding, 1); err != nil {
				t.Fatalf("recovery after repeated cuts failed: %v", err)
			}
		})
	}
}

func TestCustodyUsesProtocolBranchGrammar(t *testing.T) {
	t.Parallel()
	binary, path, artifact, _ := bundleFixture(t)
	for _, task := range []string{"task-1", "task."} {
		t.Run(task, func(t *testing.T) {
			a := artifact
			a.Ref = workerprotocol.ExpectedBranch(task, "attempt-1")
			fixtureGit(t, filepath.Dir(path), nil, "check-ref-format", a.Ref)
			fixtureGit(t, filepath.Dir(path), nil, "update-ref", a.Ref, a.Result)
			bundle := filepath.Join(t.TempDir(), "grammar.bundle")
			fixtureGit(t, filepath.Dir(path), nil, "bundle", "create", bundle, a.Ref)
			data, err := os.ReadFile(bundle)
			if err != nil {
				t.Fatal(err)
			}
			a.Size, a.SHA256 = int64(len(data)), digestBytes(data)
			spec, _, _ := identityFixture(t, artifact)
			spec.TaskID, spec.Branch = task, a.Ref
			digest, err := spec.Digest()
			if err != nil {
				t.Fatal(err)
			}
			binding := workerprotocol.Binding{TaskID: task, AttemptID: spec.AttemptID, SpecSHA256: digest, KeyID: "key-1", JobUID: "job-1", PodUID: "pod-1"}
			sealed := workerprotocol.SealedResult{Version: 1, Binding: binding, Revision: 1, TurnID: "turn-1", SealID: "seal-1", State: workerprotocol.Succeeded, ValidationSHA256: spec.ValidationDigest(), Artifact: a}
			if err := sealed.ValidateFor(spec, workerprotocol.SealRequest{Version: workerprotocol.Version, Binding: binding, Revision: 1, TurnID: "turn-1", OperationID: "seal-1"}); err != nil {
				t.Fatal(err)
			}
			s := fixtureStore(t, binary)
			if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
				t.Fatalf("Git and protocol branch rejected by custody: %v", err)
			}
			if _, err := s.Read(context.Background(), spec, binding, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, ref := range []string{"refs/heads/task/attempt.", "refs/heads/task.lock/attempt", "refs/heads/.task/attempt", "refs/heads/task../attempt", "refs/heads/task/@{attempt", "refs/heads/task//attempt"} {
		a := artifact
		a.Ref = ref
		if validArtifact(a) {
			t.Errorf("unsafe ref admitted: %q", ref)
		}
	}
}

func TestRecoveryArchivePersistenceCuts(t *testing.T) {
	t.Parallel()
	binary, _, artifact, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, artifact)
	for _, cut := range []string{"key:dir_synced", "recover:reservation_dir_synced", "recover:archive_dir_synced", "recover:source_dir_synced"} {
		t.Run(cut, func(t *testing.T) {
			wrapper, _ := importCutGit(t, binary, "unbundle")
			s := fixtureStore(t, wrapper)
			if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
				t.Fatal("import cut not reached")
			}
			recovery, err := New(s.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			reached := false
			recovery.fault = func(stage string) error {
				if stage == cut {
					reached = true
					return ErrCustody
				}
				return nil
			}
			if _, err := recovery.Recover(context.Background(), spec, binding, 1); err == nil || !reached {
				t.Fatalf("archive cut not reached: %v", err)
			}
			restarted, err := New(s.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := restarted.Recover(context.Background(), spec, binding, 1); err != nil {
				t.Fatalf("archive cut not recoverable: %v", err)
			}
			entries, err := os.ReadDir(s.root)
			if err != nil || len(entries) != 2 {
				t.Fatalf("empty reservation not reused: keys=%d err=%v", len(entries), err)
			}
		})
	}
}

func TestRecoverDoesNotRebuildCorruptPublishedRepository(t *testing.T) {
	t.Parallel()
	binary, _, artifact, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, artifact)
	s := fixtureStore(t, binary)
	if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1), "repo.git", "config")
	if err := os.WriteFile(path, []byte("foreign configuration"), 0600); err != nil {
		t.Fatal(err)
	}
	before := snapshotFiles(t, s.root)
	if _, err := s.Recover(context.Background(), spec, binding, 1); err == nil {
		t.Fatal("published corruption was rebuilt as success")
	}
	if !reflect.DeepEqual(before, snapshotFiles(t, s.root)) {
		t.Fatal("published evidence changed")
	}
}
