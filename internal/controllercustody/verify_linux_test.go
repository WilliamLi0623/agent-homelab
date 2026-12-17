//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	encodingbinary "encoding/binary"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func alteredBundle(t *testing.T, data []byte, a workerprotocol.Artifact) (string, workerprotocol.Artifact) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "altered.bundle")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	a.Size = int64(len(data))
	a.SHA256 = digestBytes(data)
	return path, a
}
func TestRejectMalformedIdentityHeadersAndPackBounds(t *testing.T) {
	t.Parallel()
	binary, path, a, data := bundleFixture(t)
	repo := filepath.Dir(path)
	for _, name := range []string{"wrong-base", "wrong-ref", "wrong-hash", "missing-object", "prerequisite", "multiple-ref", "truncated", "trailing-bytes", "large-object-count", "expanded-limit", "object-count-limit", "size-limit"} {
		t.Run(name, func(t *testing.T) {
			descriptor := a
			input := append([]byte(nil), data...)
			testPath := path
			var limits []Limits
			switch name {
			case "wrong-base":
				descriptor.Base = strings.Repeat("1", 40)
			case "wrong-ref":
				descriptor.Ref = "refs/heads/foreign"
			case "wrong-hash":
				descriptor.SHA256 = strings.Repeat("1", 64)
			case "missing-object":
				pack := fixturePack(t, repo, []byte(a.Result+"\n"), "--stdout")
				input = append([]byte("# v2 git bundle\n"+a.Result+" "+a.Ref+"\n\n"), pack...)
				descriptor.Base = a.Result
				testPath, descriptor = alteredBundle(t, input, descriptor)
			case "prerequisite":
				input = bytes.Replace(input, []byte(a.Result+" "+a.Ref), []byte("-"+a.Base+" prerequisite\n"+a.Result+" "+a.Ref), 1)
				testPath, descriptor = alteredBundle(t, input, descriptor)
			case "multiple-ref":
				input = bytes.Replace(input, []byte(a.Result+" "+a.Ref), []byte(a.Result+" "+a.Ref+"\n"+a.Result+" refs/heads/other"), 1)
				testPath, descriptor = alteredBundle(t, input, descriptor)
			case "truncated":
				testPath, descriptor = alteredBundle(t, input[:len(input)-8], descriptor)
			case "trailing-bytes":
				testPath, descriptor = alteredBundle(t, append(input, []byte("extra")...), descriptor)
			case "large-object-count":
				start := bytes.Index(input, []byte("PACK"))
				encodingbinary.BigEndian.PutUint32(input[start+8:start+12], 1<<25)
				testPath, descriptor = alteredBundle(t, input, descriptor)
			case "expanded-limit":
				limits = []Limits{{MaxExpandedBytes: 32}}
			case "object-count-limit":
				limits = []Limits{{MaxObjects: 1}}
			case "size-limit":
				descriptor.Size = workerprotocol.MaxBundleSize + 1
			}
			if err := VerifyBundle(context.Background(), binary, testPath, descriptor, limits...); err == nil {
				t.Fatal("unverified bundle accepted")
			}
		})
	}
}

func fixturePack(t *testing.T, dir string, input []byte, args ...string) []byte {
	t.Helper()
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(binary, append([]string{"pack-objects"}, args...)...)
	command.Dir = dir
	command.Stdin = bytes.NewReader(input)
	command.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	out, err := command.Output()
	if err != nil {
		t.Fatal("synthetic pack creation failed", err)
	}
	return out
}
func TestRejectCompleteButUnrelatedBase(t *testing.T) {
	t.Parallel()
	binary, path, a, _ := bundleFixture(t)
	repo := filepath.Dir(path)
	tree := fixtureGit(t, repo, nil, "mktree")
	other := fixtureGit(t, repo, nil, "commit-tree", tree, "-m", "unrelated fixture")
	pack := fixturePack(t, repo, []byte(a.Base+"\n"+other+"\n"), "--stdout", "--revs")
	a.Result = other
	data := append([]byte("# v2 git bundle\n"+other+" "+a.Ref+"\n\n"), pack...)
	path, a = alteredBundle(t, data, a)
	if err := VerifyBundle(context.Background(), binary, path, a); err == nil {
		t.Fatal("unrelated complete commits accepted")
	}
}
func TestConcurrentRetainHasOneTransferAndDurableWinner(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	first := fixtureStore(t, binary)
	second, err := New(first.root, binary, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	var start sync.WaitGroup
	start.Add(1)
	var finished sync.WaitGroup
	var successes atomic.Int32
	var transfers atomic.Int32
	for _, store := range []*Store{first, second} {
		finished.Add(1)
		go func(store *Store) {
			defer finished.Done()
			start.Wait()
			if _, err := store.Retain(context.Background(), spec, binding, sealed, &transferCounter{reader: bytes.NewReader(data), transfers: &transfers}); err == nil {
				successes.Add(1)
			}
		}(store)
	}
	start.Done()
	finished.Wait()
	// One transfer; the later Retain reads back the durable winner's custody.
	if successes.Load() != 2 || transfers.Load() != 1 {
		t.Fatalf("winners=%d transfers=%d", successes.Load(), transfers.Load())
	}
	if _, err := first.Read(context.Background(), spec, binding, 1); err != nil {
		t.Fatal(err)
	}
}

type transferCounter struct {
	reader    io.Reader
	transfers *atomic.Int32
	started   bool
}

func (r *transferCounter) Read(p []byte) (int, error) {
	if !r.started {
		r.started = true
		r.transfers.Add(1)
	}
	return r.reader.Read(p)
}
func TestLostReceiptAndDatabaseAcknowledgementDoNotNeedWorker(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	store := fixtureStore(t, binary)
	receipt, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	// The database may reject or lose its acknowledgement after filesystem custody;
	// it is deliberately not part of this adapter's authority or recovery inputs.
	key := filepath.Join(store.root, keyFor(binding.SpecSHA256, 1))
	if err := os.Rename(filepath.Join(key, "receipt.json"), filepath.Join(key, "receipt.json.lost-ack")); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(store.root, binary, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Read(context.Background(), spec, binding, 1); err == nil {
		t.Fatal("missing receipt accepted by Read")
	}
	got, err := restarted.Recover(context.Background(), spec, binding, 1)
	if err != nil || got != receipt {
		t.Fatal("local receipt recovery failed", err)
	}
}
func syntheticBinary(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic-git")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestGitTimeoutOutputLimitAndAmbientIsolation(t *testing.T) {
	_, path, a, _ := bundleFixture(t)
	for _, key := range []string{"GIT_CONFIG_COUNT", "GIT_DIR", "GIT_EXEC_PATH", "GIT_SSH_COMMAND", "SSH_AUTH_SOCK", "OPENAI_API_KEY", "PVE_TOKEN"} {
		t.Setenv(key, "synthetic-ambient-value")
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
	wrapper := syntheticBinary(t, `[ -z "${GIT_CONFIG_COUNT+x}" ] || exit 1
[ -z "${GIT_DIR+x}" ] || exit 2
[ -z "${GIT_EXEC_PATH+x}" ] || exit 3
[ -z "${GIT_SSH_COMMAND+x}" ] || exit 4
[ -z "${SSH_AUTH_SOCK+x}" ] || exit 5
[ -z "${OPENAI_API_KEY+x}" ] || exit 6
[ -z "${PVE_TOKEN+x}" ] || exit 7
exec `+quote(realGit)+` "$@"`)
	if err := VerifyBundle(context.Background(), wrapper, path, a); err != nil {
		t.Fatal("ambient environment affected verifier")
	}
	for _, body := range []string{"/usr/bin/head -c 131072 /dev/zero", "printf 'https://user:synthetic-credential@example.invalid/private' >&2; exit 1", "/bin/sleep 30 & wait"} {
		started := time.Now()
		err := VerifyBundle(context.Background(), syntheticBinary(t, body), path, a, Limits{Timeout: 100 * time.Millisecond})
		if err == nil || time.Since(started) > time.Second || strings.Contains(err.Error(), "synthetic-credential") {
			t.Fatal("unbounded or unredacted Git helper")
		}
	}
}

func TestSHA256BundleAndPackChecksum(t *testing.T) {
	t.Parallel()
	binary, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	fixtureGit(t, repo, nil, "init", "--bare", "--template=", "--object-format=sha256")
	blob := fixtureGit(t, repo, []byte("sha256 retained content"), "hash-object", "-w", "--stdin")
	tree := fixtureGit(t, repo, []byte("100644 blob "+blob+"\tdata.txt\n"), "mktree")
	base := fixtureGit(t, repo, nil, "commit-tree", tree, "-m", "sha256 base")
	result := fixtureGit(t, repo, nil, "commit-tree", tree, "-p", base, "-m", "sha256 result")
	ref := workerprotocol.ExpectedBranch("task-1", "attempt-1")
	fixtureGit(t, repo, nil, "update-ref", ref, result)
	path := filepath.Join(repo, "sha256.bundle")
	fixtureGit(t, repo, nil, "bundle", "create", path, ref)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	a := workerprotocol.Artifact{Base: base, Result: result, ObjectFormat: "sha256", Ref: ref, SHA256: digestBytes(data), Size: int64(len(data))}
	if err := VerifyBundle(context.Background(), binary, path, a); err != nil {
		t.Fatal(err)
	}
	spec, binding, sealed := identityFixture(t, a)
	store := fixtureStore(t, binary)
	if _, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read(context.Background(), spec, binding, 1); err != nil {
		t.Fatal(err)
	}
}

func TestGitDeadlineKillsDescendants(t *testing.T) {
	t.Parallel()
	_, path, a, _ := bundleFixture(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
	binary := syntheticBinary(t, "/bin/sleep 30 &\nchild=$!\nprintf '%s' \"$child\" > "+quote(pidFile)+"\nwait \"$child\"")
	if err := VerifyBundle(context.Background(), binary, path, a, Limits{Timeout: 150 * time.Millisecond}); err == nil {
		t.Fatal("timeout accepted")
	}
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		status, e := os.ReadFile(filepath.Join("/proc", string(pid), "status"))
		if os.IsNotExist(e) || strings.Contains(string(status), "State:\tZ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Git descendant survived timeout")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCompressedExpansionBoundAndRealDeltaImport(t *testing.T) {
	t.Parallel()
	for _, compressible := range []bool{true, false} {
		t.Run(map[bool]string{true: "expansion-bound", false: "real-delta-import"}[compressible], func(t *testing.T) {
			binary, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			repo := t.TempDir()
			fixtureGit(t, repo, nil, "init", "--bare", "--template=")
			content := bytes.Repeat([]byte("x"), 1<<20)
			if !compressible {
				var state uint32 = 137
				for i := range content {
					state ^= state << 13
					state ^= state >> 17
					state ^= state << 5
					content[i] = byte(state)
				}
			}
			commit := func(parent string) string {
				blob := fixtureGit(t, repo, content, "hash-object", "-w", "--stdin")
				tree := fixtureGit(t, repo, []byte("100644 blob "+blob+"\tdata.txt\n"), "mktree")
				args := []string{"commit-tree", tree, "-m", "large synthetic object"}
				if parent != "" {
					args = append(args, "-p", parent)
				}
				return fixtureGit(t, repo, nil, args...)
			}
			base := commit("")
			content[len(content)/2] = '!'
			result := commit(base)
			ref := workerprotocol.ExpectedBranch("task-1", "attempt-1")
			fixtureGit(t, repo, nil, "update-ref", ref, result)
			path := filepath.Join(repo, "large.bundle")
			fixtureGit(t, repo, nil, "bundle", "create", path, ref)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, 0600); err != nil {
				t.Fatal(err)
			}
			a := workerprotocol.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: ref, SHA256: digestBytes(data), Size: int64(len(data))}
			if compressible {
				if len(data) > 64<<10 {
					t.Fatal("fixture did not compress")
				}
				if err := VerifyBundle(context.Background(), binary, path, a, Limits{MaxExpandedBytes: 64 << 10}); err == nil {
					t.Fatal("compressed size bypassed expansion bound")
				}
				return
			}
			if err := VerifyBundle(context.Background(), binary, path, a); err != nil {
				t.Fatal("real delta pack was rejected", err)
			}
			spec, binding, sealed := identityFixture(t, a)
			store := fixtureStore(t, binary)
			if _, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
			packDir := filepath.Join(store.root, keyFor(binding.SpecSHA256, 1), "repo.git", "objects", "pack")
			indexes, err := filepath.Glob(filepath.Join(packDir, "*.idx"))
			if err != nil || len(indexes) != 1 {
				t.Fatal("missing imported pack index")
			}
			description := fixtureGit(t, repo, nil, "verify-pack", "-v", indexes[0])
			if !strings.Contains(description, "chain length =") {
				t.Fatal("fixture did not contain a real Git delta")
			}
		})
	}
}

type uncooperativeSource struct{ release chan struct{} }

func (r *uncooperativeSource) Read([]byte) (int, error) { <-r.release; return 0, io.EOF }
func (r *uncooperativeSource) Close() error             { <-r.release; return nil }
func TestTransferDeadlineDoesNotBlockInSourceClose(t *testing.T) {
	t.Parallel()
	binary, _, a, _ := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	store := fixtureStore(t, binary, Limits{Timeout: 100 * time.Millisecond})
	source := &uncooperativeSource{release: make(chan struct{})}
	defer close(source.release)
	result := make(chan error, 1)
	go func() { _, err := store.Retain(context.Background(), spec, binding, sealed, source); result <- err }()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("uncooperative source accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("source Close blocked custody cancellation")
	}
}
