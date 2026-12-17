//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func fixtureGit(t *testing.T, dir string, input []byte, args ...string) string {
	t.Helper()
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, args...)
	command.Dir = dir
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	command.Stdin = bytes.NewReader(input)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("synthetic git failed: %v: %s", err, output)
	}
	return strings.TrimSpace(string(output))
}
func bundleFixture(t *testing.T) (string, string, workerprotocol.Artifact, []byte) {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, nil, "init", "--bare", "--template=", "--initial-branch=result")
	blob := fixtureGit(t, repo, []byte("base contents\n"), "hash-object", "-w", "--stdin")
	tree := fixtureGit(t, repo, []byte("100644 blob "+blob+"\tdata.txt\n"), "mktree")
	base := fixtureGit(t, repo, nil, "commit-tree", tree, "-m", "base fixture")
	blob = fixtureGit(t, repo, []byte("retained result contents\n"), "hash-object", "-w", "--stdin")
	tree = fixtureGit(t, repo, []byte("100644 blob "+blob+"\tdata.txt\n"), "mktree")
	result := fixtureGit(t, repo, nil, "commit-tree", tree, "-p", base, "-m", "result fixture")
	ref := workerprotocol.ExpectedBranch("task-1", "attempt-1")
	fixtureGit(t, repo, nil, "update-ref", ref, result)
	path := filepath.Join(repo, "export.bundle")
	fixtureGit(t, repo, nil, "bundle", "create", path, ref)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	artifact := workerprotocol.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: ref, SHA256: hex.EncodeToString(digest[:]), Size: int64(len(data))}
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	return binary, path, artifact, data
}
func TestVerifyRealSelfContainedBundle(t *testing.T) {
	t.Parallel()
	binary, path, artifact, _ := bundleFixture(t)
	if err := VerifyBundle(context.Background(), binary, path, artifact); err != nil {
		t.Fatal(err)
	}
}

func identityFixture(t *testing.T, a workerprotocol.Artifact) (workerprotocol.Spec, workerprotocol.Binding, workerprotocol.SealedResult) {
	t.Helper()
	spec := workerprotocol.Spec{Version: 1, TaskID: "task-1", AttemptID: "attempt-1", Repository: "example/repository", RepositoryIdentity: "sha256:" + strings.Repeat("a", 64), RequestedRef: "main", CanonicalRef: "refs/heads/main", BaseCommit: a.Base, ObjectFormat: a.ObjectFormat, Branch: a.Ref, ValidationCommand: []string{"go", "test", "./..."}, InitialPromptSHA256: workerprotocol.Hash([]byte("fixture prompt")), RouteSHA256: strings.Repeat("b", 64)}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	binding := workerprotocol.Binding{TaskID: spec.TaskID, AttemptID: spec.AttemptID, SpecSHA256: digest, KeyID: "key-1", JobUID: "job-1", PodUID: "pod-1"}
	sealed := workerprotocol.SealedResult{Version: 1, Binding: binding, Revision: 1, TurnID: "turn-1", SealID: "seal-1", State: workerprotocol.Succeeded, ValidationSHA256: spec.ValidationDigest(), Artifact: a}
	if sealed.ValidateFor(spec, workerprotocol.SealRequest{Version: workerprotocol.Version, Binding: binding, Revision: 1, TurnID: "turn-1", OperationID: "seal-1"}) != nil {
		t.Fatal("invalid synthetic sealed fixture")
	}
	return spec, binding, sealed
}
func fixtureStore(t *testing.T, binary string, limits ...Limits) *Store {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := New(root, binary, uint32(os.Geteuid()), limits...)
	if err != nil {
		t.Fatal(err)
	}
	return store
}
func TestRetainedObjectsSurviveSourceLossAndFreshController(t *testing.T) {
	t.Parallel()
	binary, source, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	store := fixtureStore(t, binary)
	receipt, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Reference == "" || receipt.Sealed != sealed {
		t.Fatal("receipt lost sealed identity")
	}
	sourceRoot := filepath.Dir(source)
	offline := sourceRoot + ".offline"
	if err := os.Rename(sourceRoot, offline); err != nil {
		t.Fatal(err)
	}
	defer os.Rename(offline, sourceRoot)
	restarted, err := New(store.root, binary, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.Read(context.Background(), spec, binding, 1)
	if err != nil || got != receipt {
		t.Fatalf("fresh controller local readback failed: %v", err)
	}
	bundle, err := restarted.OpenBundle(context.Background(), spec, binding, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	imported := t.TempDir()
	bundlePath := filepath.Join(imported, "retained.bundle")
	out, err := os.OpenFile(bundlePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, bundle)
	ce := out.Close()
	if err != nil || ce != nil {
		t.Fatal("copy retained bundle failed")
	}
	fixtureGit(t, imported, nil, "init", "--bare", "--template=")
	fixtureGit(t, imported, nil, "bundle", "verify", bundlePath)
	fixtureGit(t, imported, nil, "bundle", "unbundle", bundlePath)
	fixtureGit(t, imported, nil, "update-ref", a.Ref, a.Result)
	fixtureGit(t, imported, nil, "fsck", "--full", "--strict", "--no-reflogs", a.Base, a.Result)
	if content := fixtureGit(t, imported, nil, "show", a.Result+":data.txt"); content != "retained result contents" {
		t.Fatal("retained content was not independently importable")
	}
	if err := filepath.Walk(store.root, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		want := os.FileMode(0600)
		if info.IsDir() {
			want = 0700
		}
		if info.Mode().Perm() != want {
			return errors.New("unexpected retained permissions")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEveryPersistenceCutIsLocallyReconciledOrRemainsUnknown(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	probe := fixtureStore(t, binary)
	var stages []string
	seen := map[string]bool{}
	probe.fault = func(stage string) error {
		if !seen[stage] {
			seen[stage] = true
			stages = append(stages, stage)
		}
		return nil
	}
	if _, err := probe.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			store := fixtureStore(t, binary)
			store.fault = func(at string) error {
				if at == stage {
					return syscall.ENOSPC
				}
				return nil
			}
			if _, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
				t.Fatal("fsync cut not reached")
			}
			restarted, err := New(store.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			_, err = restarted.Recover(context.Background(), spec, binding, 1)
			early := stage == "key:dir_synced" || stage == "intent.json:file_synced" || stage == "intent.json:dir_synced" || stage == "limits.json:file_synced" || stage == "limits.json:dir_synced"
			if early && err == nil {
				t.Fatal("incomplete transfer became verified")
			}
			if !early && err != nil {
				t.Fatalf("complete local bytes not recoverable at %s: %v", stage, err)
			}
			// Audit finding 1: the crash key is resumed for the same sealed
			// result, never overwritten and never replaced by a second key.
			if _, err := restarted.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
				t.Fatalf("crash key not resumed: %v", err)
			}
			retained, err := os.ReadFile(filepath.Join(store.root, keyFor(binding.SpecSHA256, 1), "artifact.bundle"))
			entries, e := os.ReadDir(store.root)
			if err != nil || !bytes.Equal(retained, data) || e != nil || len(entries) != 1 {
				t.Fatal("crash key was overwritten or duplicated")
			}
		})
	}
}

type countReader struct {
	reader io.Reader
	reads  *atomic.Int32
}

func (r countReader) Read(p []byte) (int, error) { r.reads.Add(1); return r.reader.Read(p) }
func TestSameSpecRevisionRejectsForeignBindingAndManifestWithoutTransfer(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	store := fixtureStore(t, binary)
	if _, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	foreign := binding
	foreign.PodUID = "other-pod"
	changed := sealed
	changed.Binding = foreign
	var reads atomic.Int32
	if _, err := store.Retain(context.Background(), spec, foreign, changed, countReader{bytes.NewReader(data), &reads}); err == nil || reads.Load() != 0 {
		t.Fatal("foreign binding caused another transfer")
	}
	if _, err := store.Read(context.Background(), spec, foreign, 1); err == nil {
		t.Fatal("foreign binding read retained result")
	}
	changed = sealed
	changed.TurnID = "different-turn"
	if _, err := store.Retain(context.Background(), spec, binding, changed, countReader{bytes.NewReader(data), &reads}); err == nil || reads.Load() != 0 {
		t.Fatal("different manifest reused key")
	}
}

func TestPartialTransferAndQuotaRemainChargedAcrossRestart(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	limits, _ := limitsFor(nil)
	limits.QuotaBytes = reservation(limits)
	store := fixtureStore(t, binary, limits)
	if _, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data[:len(data)/2])); err == nil {
		t.Fatal("partial transfer accepted")
	}
	restarted, err := New(store.root, binary, uint32(os.Geteuid()), limits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Recover(context.Background(), spec, binding, 1); err == nil {
		t.Fatal("partial transfer recovered as complete")
	}
	sealed.Revision = 2
	sealed.TurnID = "turn-2"
	sealed.SealID = "seal-2"
	var reads atomic.Int32
	if _, err := restarted.Retain(context.Background(), spec, binding, sealed, countReader{bytes.NewReader(data), &reads}); err == nil || reads.Load() != 0 {
		t.Fatal("failed staging escaped quota")
	}
	entries, err := os.ReadDir(store.root)
	if err != nil || len(entries) != 1 {
		t.Fatal("quota added a second key")
	}
}

func TestReceiptDoesNotHideMissingOrCorruptObjects(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	for _, mutation := range []string{"missing-pack", "corrupt-pack", "config", "alternate", "extra-ref", "promisor", "ref-lock"} {
		t.Run(mutation, func(t *testing.T) {
			store := fixtureStore(t, binary)
			if _, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(store.root, keyFor(binding.SpecSHA256, 1), "repo.git")
			switch mutation {
			case "missing-pack", "corrupt-pack":
				files, err := filepath.Glob(filepath.Join(repo, "objects", "pack", "*.pack"))
				if err != nil || len(files) != 1 {
					t.Fatal("missing pack fixture")
				}
				if mutation == "missing-pack" {
					if err := os.Rename(files[0], files[0]+".missing"); err != nil {
						t.Fatal(err)
					}
				} else {
					f, err := os.OpenFile(files[0], os.O_RDWR, 0)
					if err != nil {
						t.Fatal(err)
					}
					_, err = f.WriteAt([]byte{0}, 12)
					f.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
			case "config":
				if err := os.WriteFile(filepath.Join(repo, "config"), []byte("[include]\npath=/outside\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "alternate":
				if err := os.WriteFile(filepath.Join(repo, "objects", "info", "alternates"), []byte("/outside\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "promisor":
				files, err := filepath.Glob(filepath.Join(repo, "objects", "pack", "*.pack"))
				if err != nil || len(files) != 1 {
					t.Fatal("missing pack fixture")
				}
				if err := os.WriteFile(strings.TrimSuffix(files[0], ".pack")+".promisor", nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "ref-lock":
				if err := os.WriteFile(filepath.Join(repo, a.Ref)+".lock", []byte(a.Result+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			case "extra-ref":
				if err := os.WriteFile(filepath.Join(repo, "refs", "heads", "foreign"), []byte(a.Result+"\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.Read(context.Background(), spec, binding, 1); err == nil {
				t.Fatal("receipt hid object-store corruption")
			}
		})
	}
}

func TestNoFollowHardlinkOwnerAndRootIdentityChecks(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	for _, mutation := range []string{"symlink", "hardlink", "wide-mode", "root-replaced"} {
		t.Run(mutation, func(t *testing.T) {
			store := fixtureStore(t, binary)
			if _, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(store.root, keyFor(binding.SpecSHA256, 1), "artifact.bundle")
			switch mutation {
			case "symlink":
				if err := os.Rename(path, path+".held"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path+".held", path); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(path, path+".linked"); err != nil {
					t.Fatal(err)
				}
			case "wide-mode":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "root-replaced":
				held := store.root + ".held"
				if err := os.Rename(store.root, held); err != nil {
					t.Fatal(err)
				}
				defer os.Rename(held, store.root)
				if err := os.Mkdir(store.root, 0700); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(store.root)
			}
			if _, err := store.Read(context.Background(), spec, binding, 1); err == nil {
				t.Fatal("unsafe retained path accepted")
			}
		})
	}
	root := t.TempDir()
	if _, err := New(root, binary, uint32(os.Geteuid()+1)); err == nil {
		t.Fatal("wrong owner accepted")
	}
	linked := filepath.Join(t.TempDir(), "root")
	if err := os.Symlink(root, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := New(linked, binary, uint32(os.Geteuid())); err == nil {
		t.Fatal("symlink root accepted")
	}
}

type blockedSource struct{ closed chan struct{} }

func (r *blockedSource) Read([]byte) (int, error) { <-r.closed; return 0, io.EOF }
func (r *blockedSource) Close() error             { close(r.closed); return nil }
func TestTransferDeadlineClosesBlockedSource(t *testing.T) {
	t.Parallel()
	binary, _, a, _ := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	store := fixtureStore(t, binary, Limits{Timeout: 100 * time.Millisecond})
	started := time.Now()
	if _, err := store.Retain(context.Background(), spec, binding, sealed, &blockedSource{closed: make(chan struct{})}); err == nil || time.Since(started) > time.Second {
		t.Fatal("blocked transfer exceeded deadline")
	}
}
