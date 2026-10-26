//go:build linux

package resultcustody

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

func durableGit(t *testing.T, dir string, input []byte, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_AUTHOR_NAME=Fixture", "GIT_COMMITTER_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	c.Stdin = bytes.NewReader(input)
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git: %v: %s", err, b)
	}
	return strings.TrimSpace(string(b))
}
func durableFixture(t *testing.T) (string, Receipt, []byte) {
	t.Helper()
	repo := t.TempDir()
	durableGit(t, repo, nil, "init", "-q", "--template=", "-b", "result")
	if err := os.WriteFile(filepath.Join(repo, "data"), []byte("base"), 0600); err != nil {
		t.Fatal(err)
	}
	durableGit(t, repo, nil, "add", "data")
	durableGit(t, repo, nil, "-c", "commit.gpgsign=false", "commit", "-qm", "base")
	base := durableGit(t, repo, nil, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "data"), []byte("result"), 0600); err != nil {
		t.Fatal(err)
	}
	durableGit(t, repo, nil, "add", "data")
	durableGit(t, repo, nil, "-c", "commit.gpgsign=false", "commit", "-qm", "result")
	tip := durableGit(t, repo, nil, "rev-parse", "HEAD")
	durableGit(t, repo, nil, "bundle", "create", "result.bundle", "refs/heads/result")
	b, err := os.ReadFile(filepath.Join(repo, "result.bundle"))
	if err != nil {
		t.Fatal(err)
	}
	r := Receipt{Key: "c1:attempt:1:collect", RequestHash: strings.Repeat("a", 64), CardID: "c1", Attempt: 1, RunID: "r1", Status: "done", Base: base, Result: tip}
	return repo, reseal(r, b), b
}
func reseal(r Receipt, b []byte) Receipt {
	h := sha256.Sum256(b)
	r.SHA256 = hex.EncodeToString(h[:])
	r.Size = int64(len(b))
	return Seal(r)
}
func durableStore(t *testing.T) *DurableFilesystem {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := NewDurableFilesystem(root)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestX5DurablePublicationAndRestart(t *testing.T) {
	_, r, b := durableFixture(t)
	s := durableStore(t)
	ctx := context.Background()
	var stages []string
	s.fault = func(stage string) error {
		stages = append(stages, stage)
		if stage == "receipt.json:file_synced" {
			if _, err := os.Stat(filepath.Join(s.root, keyName(r.Key), "receipt.json")); !os.IsNotExist(err) {
				t.Fatal("receipt visible before atomic publication")
			}
		}
		return nil
	}
	if err := s.Put(ctx, r, bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	want := []string{"key:dir_synced", "intent.json:file_synced", "intent.json:dir_synced", r.SHA256 + ".bundle:file_synced", r.SHA256 + ".bundle:dir_synced", "bundle:verified", "receipt.json:file_synced", "receipt.json:dir_synced"}
	if !reflect.DeepEqual(stages, want) {
		t.Fatalf("durability order: %v", stages)
	}
	restarted, err := NewDurableFilesystem(s.root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.Read(ctx, r.Key)
	if err != nil || got != r {
		t.Fatal("restart read", err)
	}
	if restarted.Put(ctx, r, bytes.NewReader(b)) == nil {
		t.Fatal("overwrote key")
	}
	if err := filepath.Walk(s.root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if info.IsDir() {
			mode = 0700
		}
		if info.Mode().Perm() != mode {
			t.Errorf("wrong mode %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestX5DurableCrashCutsAndLostAcknowledgement(t *testing.T) {
	_, r, b := durableFixture(t)
	for _, stage := range []string{"key:dir_synced", "intent.json:file_synced", "intent.json:dir_synced", r.SHA256 + ".bundle:file_synced", r.SHA256 + ".bundle:dir_synced", "bundle:verified", "receipt.json:file_synced", "receipt.json:dir_synced"} {
		t.Run(stage, func(t *testing.T) {
			s := durableStore(t)
			s.fault = func(got string) error {
				if got == stage {
					return syscall.ENOSPC
				}
				return nil
			}
			if s.Put(context.Background(), r, bytes.NewReader(b)) == nil {
				t.Fatal("fault not reached")
			}
			restart, err := NewDurableFilesystem(s.root)
			if err != nil {
				t.Fatal(err)
			}
			got, err := restart.Read(context.Background(), r.Key)
			if stage == "receipt.json:dir_synced" {
				if err != nil || got != r {
					t.Fatal("durable lost ack not readable", err)
				}
			} else if err == nil {
				t.Fatal("incomplete receipt accepted")
			}
			if restart.Put(context.Background(), r, bytes.NewReader(b)) == nil {
				t.Fatal("crash replayed transfer")
			}
		})
	}
}

type fullDiskReader struct{ first bool }

func (r *fullDiskReader) Read(p []byte) (int, error) {
	if r.first {
		return 0, syscall.ENOSPC
	}
	r.first = true
	p[0] = 'x'
	return 1, nil
}
func TestX5DurableDiskFullAndQuota(t *testing.T) {
	_, r, b := durableFixture(t)
	s := durableStore(t)
	if s.Put(context.Background(), r, &fullDiskReader{}) == nil {
		t.Fatal("disk full accepted")
	}
	if _, err := os.Stat(filepath.Join(s.root, keyName(r.Key), r.SHA256+".bundle")); !os.IsNotExist(err) {
		t.Fatal("partial bundle published")
	}
	s = durableStore(t)
	for i := int64(0); i < CustodyQuotaBytes/MaxBundleSize; i++ {
		if err := os.Mkdir(filepath.Join(s.root, keyName(string(rune('a'+i)))), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if s.Put(context.Background(), r, bytes.NewReader(b)) == nil {
		t.Fatal("quota exceeded")
	}
	if _, err := os.Stat(filepath.Join(s.root, keyName(r.Key))); !os.IsNotExist(err) {
		t.Fatal("quota consumed new key")
	}
}

type countedReader struct {
	io.Reader
	reads *atomic.Int32
}

func (r countedReader) Read(p []byte) (int, error) { r.reads.Add(1); return r.Reader.Read(p) }
func TestX5DurableConcurrentWriters(t *testing.T) {
	_, r, b := durableFixture(t)
	s := durableStore(t)
	second, err := NewDurableFilesystem(s.root)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	var count atomic.Int32
	for _, store := range []*DurableFilesystem{s, second} {
		go func(store *DurableFilesystem) {
			results <- store.Put(context.Background(), r, countedReader{bytes.NewReader(b), &count})
		}(store)
	}
	passed := 0
	for i := 0; i < 2; i++ {
		if <-results == nil {
			passed++
		}
	}
	if passed != 1 || count.Load() != 2 {
		t.Fatalf("expected one transfer (data+EOF), passed=%d reads=%d", passed, count.Load())
	}
	if _, err := s.Read(context.Background(), r.Key); err != nil {
		t.Fatal(err)
	}
}

func TestX5DurableProcessCrash(t *testing.T) {
	_, r, b := durableFixture(t)
	s := durableStore(t)
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(os.Args[0], "-test.run=^TestX5DurableCrashHelper$")
	c.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + os.TempDir(), "X5_CRASH_ROOT=" + s.root, "X5_CRASH_RECEIPT=" + string(encoded)}
	c.Stdin = bytes.NewReader(b)
	var exit *exec.ExitError
	if err = c.Run(); !errors.As(err, &exit) || exit.ExitCode() != 23 {
		t.Fatal("crash barrier not reached", err)
	}
	if _, err = s.Read(context.Background(), r.Key); err == nil {
		t.Fatal("crash before receipt settled")
	}
	if s.Put(context.Background(), r, bytes.NewReader(b)) == nil {
		t.Fatal("crashed transfer replayed")
	}
	if _, err = os.Stat(filepath.Join(s.root, keyName(r.Key), r.SHA256+".bundle")); err != nil {
		t.Fatal("crash did not preserve transferred bytes", err)
	}
}

func TestX5DurableCrashHelper(t *testing.T) {
	root := os.Getenv("X5_CRASH_ROOT")
	if root == "" {
		return
	}
	var r Receipt
	if json.Unmarshal([]byte(os.Getenv("X5_CRASH_RECEIPT")), &r) != nil {
		os.Exit(24)
	}
	s, err := NewDurableFilesystem(root)
	if err != nil {
		os.Exit(25)
	}
	s.fault = func(stage string) error {
		if stage == "bundle:verified" {
			os.Exit(23)
		}
		return nil
	}
	_ = s.Put(context.Background(), r, os.Stdin)
	os.Exit(26)
}

func TestX5DurableSymlinkAndReplacement(t *testing.T) {
	_, r, b := durableFixture(t)
	for _, member := range []string{"root", "key", "receipt.json", "bundle"} {
		t.Run(member, func(t *testing.T) {
			s := durableStore(t)
			if err := s.Put(context.Background(), r, bytes.NewReader(b)); err != nil {
				t.Fatal(err)
			}
			path := s.root
			switch member {
			case "key":
				path = filepath.Join(path, keyName(r.Key))
			case "receipt.json":
				path = filepath.Join(path, keyName(r.Key), member)
			case "bundle":
				path = filepath.Join(path, keyName(r.Key), r.SHA256+".bundle")
			}
			if err := os.Rename(path, path+"-saved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+"-saved", path); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Read(context.Background(), r.Key); err == nil {
				t.Fatal("symlink accepted")
			}
		})
	}
	s := durableStore(t)
	if err := os.Rename(s.root, s.root+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(s.root, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(context.Background(), r.Key); !errors.Is(err, ErrCustody) {
		t.Fatal("replaced root accepted", err)
	}
}

func TestX5HostileBundles(t *testing.T) {
	repo, r, original := durableFixture(t)
	for _, variant := range []string{"digest", "truncated", "missing-base", "oversize", "traversal-ref", "config-ref", "extra-ref", "not-descendant", "git-config-object", "git-hook-object"} {
		t.Run(variant, func(t *testing.T) {
			b := append([]byte(nil), original...)
			receipt := r
			switch variant {
			case "digest":
				b[len(b)-1] ^= 1
			case "truncated":
				b = b[:len(b)/2]
				receipt = reseal(receipt, b)
			case "missing-base":
				receipt.Base = strings.Repeat("f", 40)
				receipt = Seal(receipt)
			case "oversize":
				receipt.Size = MaxBundleSize + 1
				receipt = Seal(receipt)
			case "traversal-ref":
				b = bytes.Replace(b, []byte("refs/heads/result"), []byte("refs/heads/../../config"), 1)
				receipt = reseal(receipt, b)
			case "config-ref":
				b = bytes.Replace(b, []byte("refs/heads/result"), []byte("config"), 1)
				receipt = reseal(receipt, b)
			case "extra-ref":
				b = bytes.Replace(b, []byte("\n\n"), []byte("\n"+r.Result+" refs/heads/extra\n\n"), 1)
				receipt = reseal(receipt, b)
			case "not-descendant", "git-config-object", "git-hook-object":
				tree := durableGit(t, repo, nil, "rev-parse", r.Result+"^{tree}")
				if variant != "not-descendant" {
					blob := durableGit(t, repo, []byte("synthetic inert payload"), "hash-object", "-w", "--stdin")
					name := "config"
					if variant == "git-hook-object" {
						name = "hooks"
					}
					inner := durableGit(t, repo, []byte("100644 blob "+blob+"\t"+name+"\n"), "mktree")
					tree = durableGit(t, repo, []byte("040000 tree "+inner+"\t.git\n"), "mktree")
				}
				args := []string{"commit-tree", tree}
				if variant != "not-descendant" {
					args = append(args, "-p", r.Result)
				}
				tip := durableGit(t, repo, []byte("hostile fixture\n"), args...)
				if variant != "not-descendant" {
					durableGit(t, repo, nil, "merge-base", "--is-ancestor", r.Base, tip)
				}
				durableGit(t, repo, nil, "update-ref", "refs/heads/hostile", tip)
				durableGit(t, repo, nil, "bundle", "create", "hostile.bundle", "refs/heads/hostile", "refs/heads/result")
				var err error
				b, err = os.ReadFile(filepath.Join(repo, "hostile.bundle"))
				if err != nil {
					t.Fatal(err)
				}
				// Keep both histories in the pack but advertise only the untrusted
				// tip. Ancestry/object checks, not ref-count checks, must refuse it.
				b = bytes.Replace(b, []byte(r.Result+" refs/heads/result\n"), nil, 1)
				receipt.Result = tip
				receipt = reseal(receipt, b)
			}
			s := durableStore(t)
			if s.Put(context.Background(), receipt, bytes.NewReader(b)) == nil {
				t.Fatal("hostile bundle accepted")
			}
			if _, err := s.Read(context.Background(), receipt.Key); err == nil {
				t.Fatal("hostile bundle granted receipt")
			}
		})
	}
}

// Independently build single-ref, self-contained bundles with valid ancestry.
// Neither missing objects, unrelated history nor a malformed ref can mask fsck.
func TestX5DescendantGitObjects(t *testing.T) {
	for _, kind := range []string{"config", "hooks", "benign"} {
		t.Run(kind, func(t *testing.T) {
			repo, receipt, _ := durableFixture(t)
			blob := durableGit(t, repo, []byte("synthetic inert payload"), "hash-object", "-w", "--stdin")
			var inner string
			if kind == "hooks" {
				hooks := durableGit(t, repo, []byte("100755 blob "+blob+"\tpre-commit\n"), "mktree")
				inner = durableGit(t, repo, []byte("040000 tree "+hooks+"\thooks\n"), "mktree")
			} else {
				inner = durableGit(t, repo, []byte("100644 blob "+blob+"\tconfig\n"), "mktree")
			}
			name := ".git"
			if kind == "benign" {
				name = "safe"
			}
			tree := durableGit(t, repo, []byte("040000 tree "+inner+"\t"+name+"\n"), "mktree")
			tip := durableGit(t, repo, []byte("descendant fixture\n"), "commit-tree", tree, "-p", receipt.Result)
			durableGit(t, repo, nil, "update-ref", "refs/heads/descendant", tip)
			durableGit(t, repo, nil, "bundle", "create", "descendant.bundle", "refs/heads/descendant")
			bundle := filepath.Join(repo, "descendant.bundle")
			data, err := os.ReadFile(bundle)
			if err != nil {
				t.Fatal(err)
			}
			receipt.Result = tip
			receipt = reseal(receipt, data)
			if err := validateBundleHeader(bundle, receipt); err != nil {
				t.Fatal("fixture header", err)
			}
			imported := t.TempDir()
			durableGit(t, imported, nil, "init", "--bare", "-q", "--template=")
			durableGit(t, imported, nil, "bundle", "verify", bundle)
			durableGit(t, imported, nil, "bundle", "unbundle", bundle)
			durableGit(t, imported, nil, "cat-file", "-e", receipt.Base+"^{commit}")
			durableGit(t, imported, nil, "merge-base", "--is-ancestor", receipt.Base, tip)
			store := durableStore(t)
			err = store.Put(context.Background(), receipt, bytes.NewReader(data))
			if kind == "benign" {
				if err != nil {
					t.Fatal("benign descendant refused", err)
				}
				if got, err := store.Read(context.Background(), receipt.Key); err != nil || got != receipt {
					t.Fatal("benign receipt", err)
				}
			} else {
				if err == nil {
					t.Fatal("descendant hostile object accepted")
				}
				if _, err := store.Read(context.Background(), receipt.Key); err == nil {
					t.Fatal("hostile object granted custody")
				}
			}
		})
	}
}
