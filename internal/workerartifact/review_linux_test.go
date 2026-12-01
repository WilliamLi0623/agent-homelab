//go:build linux

package workerartifact

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"golang.org/x/sys/unix"
)

func TestExportAfterRepositoryMaintenance(t *testing.T) {
	for _, maintenance := range []string{"loose", "repack", "gc"} {
		t.Run(maintenance, func(t *testing.T) {
			work, base, result := objectFixture(t, "sha1")
			if maintenance == "gc" {
				gitFixture(t, work, "", "gc", "--quiet")
			}
			if maintenance == "repack" {
				gitFixture(t, work, "", "repack", "-ad")
			}
			gitFixture(t, work, "", "fsck", "--full", "--strict")
			if maintenance == "gc" {
				for _, name := range []string{"commit-graph", "packs"} {
					if _, err := os.Stat(filepath.Join(work, ".git", "objects", "info", name)); err != nil {
						t.Fatalf("maintenance fixture missing %s: %v", name, err)
					}
				}
			}
			root := privateDir(t)
			s, err := Open(root, work)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			a, err := s.Export(context.Background(), "/usr/bin/git", work, wp.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: "refs/heads/codex/task/attempt"})
			if err != nil {
				t.Fatalf("valid maintained workspace not exportable: %v", err)
			}
			if err := controllercustody.VerifyBundle(context.Background(), "/usr/bin/git", filepath.Join(root, "bundle-"+a.SHA256+".bundle"), a); err != nil {
				t.Fatal(err)
			}
			entries, err := os.ReadDir(filepath.Join(root, "export.pending", "objects", "info"))
			if err != nil || len(entries) != 0 {
				t.Fatalf("workspace metadata copied into export: %v", err)
			}
		})
	}
}

func TestExportOnlyIgnoresRegularDerivedInfo(t *testing.T) {
	for _, name := range []string{"commit-graph", "packs", "alternates", "http-alternates", "unknown"} {
		for _, kind := range []string{"regular", "symlink", "hardlink", "fifo", "directory"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				work, base, result := objectFixture(t, "sha1")
				path := filepath.Join(work, ".git", "objects", "info", name)
				var err error
				switch kind {
				case "regular":
					err = os.WriteFile(path, []byte("unused synthetic metadata"), 0600)
				case "directory":
					err = os.Mkdir(path, 0700)
				case "fifo":
					err = unix.Mkfifo(path, 0600)
				case "symlink", "hardlink":
					source := filepath.Join(t.TempDir(), "metadata")
					if err := os.WriteFile(source, []byte("unused synthetic metadata"), 0600); err != nil {
						t.Fatal(err)
					}
					if kind == "symlink" {
						err = os.Symlink(source, path)
					} else {
						err = os.Link(source, path)
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				s, err := Open(privateDir(t), work)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				_, err = s.Export(context.Background(), "/usr/bin/git", work, wp.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: "refs/heads/codex/task/attempt"})
				allowed := kind == "regular" && (name == "commit-graph" || name == "packs")
				if (err == nil) != allowed {
					t.Fatalf("export err=%v, allowed=%v", err, allowed)
				}
			})
		}
	}
}

func TestJournalWorkspaceOverlapWithoutLockMasking(t *testing.T) {
	root := filepath.Join(privateDir(t), "control")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, workspace := range []string{"/", filepath.Dir(root), root, filepath.Join(root, "workspace"), root + "-sibling", filepath.Join(filepath.Dir(root), "workspace")} {
		t.Run(filepath.Base(workspace), func(t *testing.T) {
			s, err := Open(root, workspace)
			allowed := workspace == root+"-sibling" || workspace == filepath.Join(filepath.Dir(root), "workspace")
			if s != nil {
				s.Close()
			}
			if (err == nil) != allowed {
				t.Fatalf("overlap admission err=%v, allowed=%v", err, allowed)
			}
		})
	}
}

func TestExportCannotSubstituteWorkspaceAfterOpen(t *testing.T) {
	work, base, result := objectFixture(t, "sha1")
	root := privateDir(t)
	s, err := Open(root, filepath.Join(t.TempDir(), "admitted-workspace"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Export(context.Background(), "/usr/bin/git", work, wp.Artifact{Base: base, Result: result, ObjectFormat: "sha1", Ref: "refs/heads/codex/task/attempt"}); err == nil {
		t.Error("export bypassed Open workspace admission")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Error("refused workspace created export staging")
	}
}
