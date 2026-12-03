//go:build linux

package workerartifact

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func gitFixture(t *testing.T, dir, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("/usr/bin/git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=Synthetic Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Synthetic Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid"}
	cmd.Stdin = strings.NewReader(input)
	out, e := cmd.Output()
	if e != nil {
		t.Fatal("synthetic Git fixture failed")
	}
	return strings.TrimSpace(string(out))
}

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	return dir
}
func objectFixture(t *testing.T, format string) (string, string, string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "workspace")
	if e := os.Mkdir(work, 0700); e != nil {
		t.Fatal(e)
	}
	gitFixture(t, work, "", "init", "--template=", "--object-format="+format, ".")
	blob := gitFixture(t, work, "initial\n", "hash-object", "-w", "--stdin")
	tree := gitFixture(t, work, "100644 blob "+blob+"\tmarker.txt\n", "mktree")
	base := gitFixture(t, work, "base\n", "commit-tree", tree)
	blob = gitFixture(t, work, "result\n", "hash-object", "-w", "--stdin")
	tree = gitFixture(t, work, "100644 blob "+blob+"\tmarker.txt\n", "mktree")
	result := gitFixture(t, work, "result\n", "commit-tree", tree, "-p", base)
	gitFixture(t, work, "", "update-ref", "HEAD", result)
	return work, base, result
}

func TestExportFixedOIDImportsIndependentlyAndRetainsExactBytes(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			work, base, result := objectFixture(t, format)
			root := privateDir(t)
			s, e := Open(root, work)
			if e != nil {
				t.Fatal(e)
			}
			a, e := s.Export(context.Background(), "/usr/bin/git", work, wp.Artifact{Base: base, Result: result, ObjectFormat: format, Ref: "refs/heads/codex/task/attempt"})
			if e != nil {
				t.Fatal(e)
			}
			f, e := s.Bundle(a.SHA256, a.Size)
			if e != nil {
				t.Fatal(e)
			}
			before, e := io.ReadAll(f)
			f.Close()
			if e != nil || wp.Hash(before) != a.SHA256 {
				t.Fatal("retained digest mismatch")
			}
			if controllercustody.VerifyBundle(context.Background(), "/usr/bin/git", filepath.Join(root, "bundle-"+a.SHA256+".bundle"), a) != nil {
				t.Fatal("independent import failed")
			}
			gitFixture(t, work, "", "update-ref", "HEAD", base)
			s.Close()
			reopened, e := Open(root, work)
			if e != nil {
				t.Fatal(e)
			}
			defer reopened.Close()
			f, e = reopened.Bundle(a.SHA256, a.Size)
			if e != nil {
				t.Fatal(e)
			}
			after, e := io.ReadAll(f)
			f.Close()
			if e != nil || !bytes.Equal(before, after) {
				t.Fatal("workspace movement or restart changed retained export")
			}
			if _, e = reopened.Export(context.Background(), "/usr/bin/git", work, a); e == nil {
				t.Fatal("existing seal export was silently regenerated")
			}
		})
	}
}

func TestExportRejectsWorkspaceAlternatesAndSymlinkObjects(t *testing.T) {
	for _, kind := range []string{"alternates", "symlink", "hardlink"} {
		t.Run(kind, func(t *testing.T) {
			work, base, result := objectFixture(t, "sha1")
			objects := filepath.Join(work, ".git", "objects")
			switch kind {
			case "alternates":
				if e := os.WriteFile(filepath.Join(objects, "info", "alternates"), []byte("/untrusted\n"), 0600); e != nil {
					t.Fatal(e)
				}
			case "symlink":
				if e := os.Symlink(filepath.Join(objects, result[:2], result[2:]), filepath.Join(objects, result[:2], strings.Repeat("a", 38))); e != nil {
					t.Fatal(e)
				}
			case "hardlink":
				if e := os.Link(filepath.Join(objects, result[:2], result[2:]), filepath.Join(t.TempDir(), "object-link")); e != nil {
					t.Fatal(e)
				}
			}
			s, e := Open(privateDir(t), work)
			if e != nil {
				t.Fatal(e)
			}
			defer s.Close()
			if _, e = s.Export(context.Background(), "/usr/bin/git", work, wp.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: "refs/heads/codex/task/attempt"}); e == nil {
				t.Fatal("unsafe object source exported")
			}
		})
	}
}

func TestPrivateJournalExclusiveNoOverwriteAndNoSymlink(t *testing.T) {
	root := privateDir(t)
	work := filepath.Join(t.TempDir(), "workspace")
	s, e := Open(root, work)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if other, e := Open(root, work); e == nil {
		other.Close()
		t.Fatal("parallel journal owner accepted")
	}
	if e = s.Create("turn-0000000001.intent", []byte("first")); e != nil {
		t.Fatal(e)
	}
	if e = s.Create("turn-0000000001.intent", []byte("other")); e == nil {
		t.Fatal("durable record overwritten")
	}
	got, e := s.Read("turn-0000000001.intent", 100)
	if e != nil || string(got) != "first" {
		t.Fatal("original record changed")
	}
	if e = os.Symlink(filepath.Join(root, "turn-0000000001.intent"), filepath.Join(root, "other")); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Read("other", 100); e == nil {
		t.Fatal("journal followed symlink")
	}
	if _, e = s.Read("../outside", 100); e == nil {
		t.Fatal("journal escaped root")
	}
	for _, path := range []string{root, filepath.Join(root, "workspace")} {
		if other, e := Open(root, path); e == nil {
			other.Close()
			t.Fatal("control root overlaps workspace")
		}
	}
}

func TestSourcePolicyFileOwnerModeAndNoFollow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "policy")
	if e := os.WriteFile(path, []byte(`{"fixture":"only"}`), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := ReadOwnedFile(path, uint32(os.Geteuid()), 100); e != nil {
		t.Fatal(e)
	}
	if _, e := ReadOwnedFile(path, uint32(os.Geteuid())+1, 100); e == nil {
		t.Fatal("wrong policy owner accepted")
	}
	if e := os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e := ReadOwnedFile(path, uint32(os.Geteuid()), 100); e == nil {
		t.Fatal("public policy accepted")
	}
	if e := os.Chmod(path, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(dir, filepath.Join(dir, "link")); e != nil {
		t.Fatal(e)
	}
	if _, e := ReadOwnedFile(filepath.Join(dir, "link", "policy"), uint32(os.Geteuid()), 100); e == nil {
		t.Fatal("symlink policy ancestry accepted")
	}
}

func TestExportRemainsOnPinnedRootAfterPathRebinding(t *testing.T) {
	work, base, result := objectFixture(t, "sha1")
	parent := privateDir(t)
	root := filepath.Join(parent, "control")
	if e := os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	s, e := Open(root, work)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	if e = os.Rename(root, root+"-retained"); e != nil {
		t.Fatal(e)
	}
	if e = os.Mkdir(root, 0700); e != nil {
		t.Fatal(e)
	}
	a, e := s.Export(context.Background(), "/usr/bin/git", work, wp.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: "refs/heads/codex/task/attempt"})
	if e != nil {
		t.Fatal(e)
	}
	f, e := s.Bundle(a.SHA256, a.Size)
	if e != nil {
		t.Fatal(e)
	}
	f.Close()
	entries, e := os.ReadDir(root)
	if e != nil || len(entries) != 0 {
		t.Fatal("export wrote through the rebound root pathname")
	}
}

func TestBundleReadRejectsChangedRetainedBytes(t *testing.T) {
	work, base, result := objectFixture(t, "sha1")
	root := privateDir(t)
	s, e := Open(root, work)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	a, e := s.Export(context.Background(), "/usr/bin/git", work, wp.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: "refs/heads/codex/task/attempt"})
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(root, "bundle-"+a.SHA256+".bundle")
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	data[len(data)-1] ^= 1
	if e = os.WriteFile(path, data, 0600); e != nil {
		t.Fatal(e)
	}
	if f, e := s.Bundle(a.SHA256, a.Size); e == nil {
		f.Close()
		t.Fatal("bundle read accepted modified bytes")
	}
}
