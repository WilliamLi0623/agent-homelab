//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// Real local Git is necessary here: fake argv checks cannot establish Git's
// object-format or repository-discovery semantics. All fixture data is synthetic.
func realPreparationFixture(t *testing.T, format string) (config, dependencies, []string, func(...string) []byte) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable")
	}
	git, err = filepath.Abs(git)
	must(t, err)
	cfg, d, dir, _ := preparationFixture(t)
	previous := syscall.Umask(0077)
	t.Cleanup(func() { syscall.Umask(previous) })
	invoke := func(args ...string) []byte {
		t.Helper()
		c := exec.Command(git, args...)
		c.Env = append(gitEnvironment(), "GIT_AUTHOR_NAME=Synthetic", "GIT_AUTHOR_EMAIL=synthetic@example.invalid", "GIT_COMMITTER_NAME=Synthetic", "GIT_COMMITTER_EMAIL=synthetic@example.invalid")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("synthetic git fixture: %v", err)
		}
		return out
	}
	src := filepath.Join(dir, "source")
	invoke("-c", "init.defaultBranch=task", "init", "--object-format="+format, "--template=", src)
	must(t, os.WriteFile(filepath.Join(src, "README"), []byte("synthetic source\n"), 0600))
	invoke("-C", src, "add", ".")
	invoke("-C", src, "-c", "commit.gpgsign=false", "commit", "-m", "synthetic source")
	base := strings.TrimSpace(string(invoke("-C", src, "rev-parse", "HEAD")))
	bundle := filepath.Join(dir, "inbox", "slot-P1.bundle")
	must(t, os.Remove(bundle))
	invoke("-C", src, "bundle", "create", bundle, "HEAD")
	must(t, os.Chmod(bundle, 0644))
	cfg.gitPath = git
	d.child = nativeChild
	args := worktreeArgs("prepare")
	args[5] = base
	return cfg, d, args, invoke
}

func TestRealGitObjectFormatsAndObjective(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			cfg, d, args, invoke := realPreparationFixture(t, format)
			code, out := call(cfg, d, args, frame("worktree", nil))
			if code != 0 {
				t.Fatalf("prepare: %d %q", code, out)
			}
			if got := string(invoke("--git-dir="+filepath.Join(cfg.roots, repositoryName), "rev-parse", "--show-object-format")); got != format+"\n" {
				t.Fatal("wrong destination object format")
			}
			args[0] = "check"
			before := snapshot(t, cfg.roots)
			code, out = call(cfg, d, args, frame("worktree", nil))
			if code != 0 {
				t.Fatalf("check: %d %q", code, out)
			}
			if before != snapshot(t, cfg.roots) {
				t.Fatal("worktree check wrote")
			}
			marker := []byte("synthetic format objective marker\n")
			for _, op := range []string{"prepare", "check"} {
				input := marker
				if op == "check" {
					input = nil
				}
				before = snapshot(t, cfg.roots)
				code, out = call(cfg, d, []string{op, "objective"}, frame("objective", input))
				if code != 0 || strings.Contains(out, string(marker)) {
					t.Fatalf("objective %s: %d %q", op, code, out)
				}
				if op == "check" && before != snapshot(t, cfg.roots) {
					t.Fatal("objective check wrote")
				}
			}
			if len(invoke("-C", filepath.Join(cfg.roots, worktreeName), "--no-optional-locks", "status", "--porcelain")) != 0 {
				t.Fatal("objective visible in status")
			}
		})
	}
}

func TestRealGitInstalledBundleHandoff(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			cfg, d, args, _ := realPreparationFixture(t, format)
			// Consume the synthetic real bundle as P1 input, leaving no bundle
			// in the inbox for P2 unless install publishes it correctly.
			bundle := filepath.Join(filepath.Dir(cfg.roots), "inbox", "slot-P1.bundle")
			data, err := os.ReadFile(bundle)
			must(t, err)
			must(t, os.Remove(bundle))
			d.ids = func() (int, int) { return int(cfg.ownerUID), int(cfg.ownerUID) }
			code, out := call(cfg, d, []string{"install", "workload-bundle", "--bundle-effect", args[3]}, frame("workload-bundle", data))
			if code != 0 || out != fmt.Sprintf("ok %x\n", sha256.Sum256(data)) {
				t.Fatalf("install: %d %q", code, out)
			}
			d.ids = func() (int, int) { return cfg.runUID, cfg.runUID }
			code, out = call(cfg, d, args, frame("worktree", nil))
			const want = "ok canonical=true head_match=true branch_match=true clean=true hooks_absent=true\n"
			if code != 0 || out != want {
				t.Fatalf("prepare installed bundle: %d %q", code, out)
			}
			args[0] = "check"
			before := snapshot(t, filepath.Dir(cfg.roots))
			code, out = call(cfg, d, args, frame("worktree", nil))
			if code != 0 || out != want || before != snapshot(t, filepath.Dir(cfg.roots)) {
				t.Fatalf("check installed worktree: %d %q", code, out)
			}
		})
	}
}

func TestRealGitBundleFormatMismatch(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			cfg, d, args, _ := realPreparationFixture(t, format)
			if format == "sha1" {
				args[5] = strings.Repeat("a", 64)
			} else {
				args[5] = strings.Repeat("a", 40)
			}
			calls := 0
			original := d.child
			d.child = func(c childCommand) ([]byte, error) { calls++; return original(c) }
			before := snapshot(t, cfg.roots)
			code, out := call(cfg, d, args, frame("worktree", nil))
			if before != snapshot(t, cfg.roots) {
				t.Fatal("mismatched format wrote")
			}
			if code == 0 || out != "refused bundle\n" || calls != 0 {
				t.Fatalf("mismatched format reached git: %d %q calls=%d", code, out, calls)
			}
			for _, name := range []string{repositoryName, templateName, worktreeName} {
				if _, err := os.Lstat(filepath.Join(cfg.roots, name)); !os.IsNotExist(err) {
					t.Fatal("mismatched format created preparation directory")
				}
			}
		})
	}
}

func TestRealGitCanonicalWorktreeRedirection(t *testing.T) {
	cfg, d, args, invoke := realPreparationFixture(t, "sha1")
	code, out := call(cfg, d, args, frame("worktree", nil))
	if code != 0 {
		t.Fatalf("prepare: %d %q", code, out)
	}
	repo := filepath.Join(cfg.roots, repositoryName)
	wt := filepath.Join(cfg.roots, worktreeName)
	outside := filepath.Join(t.TempDir(), "clean-copy")
	must(t, os.Mkdir(outside, 0700))
	must(t, os.WriteFile(filepath.Join(outside, "README"), []byte("synthetic source\n"), 0600))
	invoke("--git-dir="+repo, "config", "core.worktree", outside)
	invoke("--git-dir="+repo, "config", "core.bare", "false")
	must(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+repo+"\n"), 0600))
	invoke("--git-dir="+repo, "symbolic-ref", "HEAD", args[7])
	invoke("--git-dir="+repo, "read-tree", args[5])
	must(t, os.WriteFile(filepath.Join(wt, "README"), []byte("synthetic dirty policy worktree\n"), 0600))
	if got := invoke("-C", wt, "rev-parse", "--show-toplevel"); string(got) != outside+"\n" {
		t.Fatal("fixture did not redirect Git")
	}
	if got := invoke("-C", wt, "--no-optional-locks", "status", "--porcelain"); len(bytes.TrimSpace(got)) != 0 {
		t.Fatal("fixture external copy is dirty")
	}
	args[0] = "check"
	before := snapshot(t, cfg.roots)
	code, out = call(cfg, d, args, frame("worktree", nil))
	if code == 0 || out != "refused worktree\n" {
		t.Fatalf("redirected dirty worktree certified: %d %q", code, out)
	}
	if before != snapshot(t, cfg.roots) {
		t.Fatal("refusing check wrote")
	}
}

func TestRealGitObjectiveRejectsRedirectedWorktree(t *testing.T) {
	for _, op := range []string{"prepare", "check"} {
		t.Run(op, func(t *testing.T) {
			cfg, d, args, invoke := realPreparationFixture(t, "sha1")
			code, out := call(cfg, d, args, frame("worktree", nil))
			if code != 0 {
				t.Fatalf("prepare worktree: %d %q", code, out)
			}
			marker := []byte("synthetic redirected objective marker\n")
			if op == "check" {
				code, out = call(cfg, d, []string{"prepare", "objective"}, frame("objective", marker))
				if code != 0 {
					t.Fatalf("prepare objective: %d %q", code, out)
				}
			}
			repo := filepath.Join(cfg.roots, repositoryName)
			wt := filepath.Join(cfg.roots, worktreeName)
			outside := t.TempDir()
			must(t, os.WriteFile(filepath.Join(outside, "README"), []byte("synthetic source\n"), 0600))
			invoke("--git-dir="+repo, "config", "core.worktree", outside)
			invoke("--git-dir="+repo, "config", "core.bare", "false")
			must(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+repo+"\n"), 0600))
			invoke("--git-dir="+repo, "symbolic-ref", "HEAD", args[7])
			invoke("--git-dir="+repo, "read-tree", args[5])
			must(t, os.WriteFile(filepath.Join(wt, "README"), []byte("synthetic dirty policy worktree\n"), 0600))
			if got := invoke("-C", wt, "rev-parse", "--show-toplevel"); string(got) != outside+"\n" {
				t.Fatal("fixture did not redirect Git")
			}
			if got := invoke("-C", wt, "--no-optional-locks", "status", "--porcelain"); len(got) != 0 {
				t.Fatal("fixture external copy is dirty")
			}
			if got := invoke("--git-dir="+repo, "--work-tree="+wt, "--no-optional-locks", "status", "--porcelain", "--", "README"); !bytes.Contains(got, []byte("README")) {
				t.Fatal("fixture policy worktree is not dirty")
			}
			before := snapshot(t, cfg.roots) + snapshot(t, outside)
			args[0] = "check"
			code, out = call(cfg, d, args, frame("worktree", nil))
			if code != 1 || out != "refused worktree\n" {
				t.Fatalf("redirected worktree accepted: %d %q", code, out)
			}
			input := marker
			if op == "check" {
				input = nil
			}
			code, out = call(cfg, d, []string{op, "objective"}, frame("objective", input))
			if op == "prepare" {
				for _, path := range []string{filepath.Join(wt, objectiveName), filepath.Join(repo, "info", "exclude"), filepath.Join(outside, objectiveName)} {
					if _, err := os.Lstat(path); !os.IsNotExist(err) {
						t.Error("refused preparation wrote an objective or exclusion")
					}
				}
			}
			if before != snapshot(t, cfg.roots)+snapshot(t, outside) {
				t.Error("redirected objective operation wrote")
			}
			if code != 1 || out != "refused worktree\n" {
				t.Fatalf("redirected objective %s accepted: %d %q", op, code, out)
			}
		})
	}
}

func TestBundleObjectFormatHeaders(t *testing.T) {
	for _, tc := range []struct {
		header, format string
		ok             bool
	}{
		{"# v2 git bundle\n\n", "sha1", true},
		{"# v2 git bundle\n\n", "sha256", false},
		{"# v3 git bundle\n\n", "sha1", true},
		{"# v3 git bundle\n@object-format=sha1\n\n", "sha1", true},
		{"# v3 git bundle\n@object-format=sha256\n\n", "sha256", true},
		{"# v3 git bundle\n@object-format=sha256\n\n", "sha1", false},
		{"# v3 git bundle\n@object-format=sha1\n\n", "sha256", false},
		{"# v2 git bundle\n@object-format=sha256\n\n", "sha256", false},
		{"# v3 git bundle\n@object-format=unknown\n\n", "sha1", false},
		{"# v3 git bundle\n@object-format=sha1\n@object-format=sha1\n\n", "sha1", false},
		{"# v3 git bundle\n@object-format=sha256\n@object-format=sha1\n\n", "sha1", false},
		{"# v3 git bundle\n@object-format=sha256\n", "sha256", false},
		{"synthetic-invalid\n\n", "sha1", false},
	} {
		if got := bundleFormatMatches([]byte(tc.header+"synthetic pack bytes"), tc.format); got != tc.ok {
			t.Errorf("header %q format %s: got %t", tc.header, tc.format, got)
		}
	}
}

func TestRealGitWorktreeLinkage(t *testing.T) {
	for _, failure := range []string{"core-worktree-exact", "core-worktree-other", "commondir", "backlink", "gitfile-symlink", "gitdir-symlink"} {
		t.Run(failure, func(t *testing.T) {
			cfg, d, args, invoke := realPreparationFixture(t, "sha1")
			code, out := call(cfg, d, args, frame("worktree", nil))
			if code != 0 {
				t.Fatalf("prepare: %d %q", code, out)
			}
			repo := filepath.Join(cfg.roots, repositoryName)
			wt := filepath.Join(cfg.roots, worktreeName)
			gitdir := filepath.Join(repo, "worktrees", worktreeName)
			switch failure {
			case "core-worktree-exact":
				invoke("--git-dir="+repo, "config", "core.worktree", wt)
			case "core-worktree-other":
				invoke("--git-dir="+repo, "config", "core.worktree", t.TempDir())
			case "commondir":
				must(t, os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../../../synthetic-other\n"), 0600))
			case "backlink":
				must(t, os.WriteFile(filepath.Join(gitdir, "gitdir"), []byte(filepath.Join(cfg.roots, "synthetic-other", ".git")+"\n"), 0600))
			case "gitfile-symlink":
				p := filepath.Join(wt, ".git")
				must(t, os.Rename(p, p+".retained"))
				must(t, os.Symlink(p+".retained", p))
			case "gitdir-symlink":
				must(t, os.Rename(gitdir, gitdir+".retained"))
				must(t, os.Symlink(gitdir+".retained", gitdir))
			}
			args[0] = "check"
			before := snapshot(t, cfg.roots)
			code, out = call(cfg, d, args, frame("worktree", nil))
			if failure == "core-worktree-exact" {
				if code != 0 {
					t.Fatalf("expected path refused: %d %q", code, out)
				}
			} else if code == 0 || out != "refused worktree\n" {
				t.Fatalf("redirected linkage certified: %d %q", code, out)
			}
			if before != snapshot(t, cfg.roots) {
				t.Fatal("linkage check wrote")
			}
		})
	}
}

func TestWorktreeLocationEvidence(t *testing.T) {
	for _, probe := range []string{"--show-toplevel", "--absolute-git-dir", "core.worktree"} {
		t.Run(probe, func(t *testing.T) {
			cfg, d, _, _ := preparationFixture(t)
			prepareWorktree(t, cfg, d)
			original := d.child
			d.child = func(c childCommand) ([]byte, error) {
				if slices.Contains(c.args, probe) {
					return []byte("/synthetic-other\n"), nil
				}
				return original(c)
			}
			code, out := call(cfg, d, worktreeArgs("check"), frame("worktree", nil))
			if code == 0 || out != "refused worktree\n" {
				t.Fatalf("bad location evidence accepted: %d %q", code, out)
			}
		})
	}
	cfg, d, _, calls := preparationFixture(t)
	prepareWorktree(t, cfg, d)
	for _, c := range *calls {
		if slices.Contains(c.args, "status") && (!slices.Contains(c.args, "--git-dir="+filepath.Join(cfg.roots, repositoryName, "worktrees", worktreeName)) || !slices.Contains(c.args, "--work-tree="+filepath.Join(cfg.roots, worktreeName))) {
			t.Fatal("status lacks explicit repository/worktree")
		}
	}
}

func TestObjectiveLocationEvidence(t *testing.T) {
	for _, op := range []string{"prepare", "check"} {
		for _, probe := range []string{"--show-toplevel", "--absolute-git-dir", "--git-common-dir", "core.worktree"} {
			t.Run(op+"/"+probe, func(t *testing.T) {
				cfg, d, _, _ := preparationFixture(t)
				prepareWorktree(t, cfg, d)
				original := d.child
				d.child = func(c childCommand) ([]byte, error) {
					if slices.Contains(c.args, probe) {
						return []byte("/synthetic-other\n"), nil
					}
					return original(c)
				}
				input := []byte("synthetic objective marker\n")
				if op == "check" {
					input = nil
				}
				before := snapshot(t, cfg.roots)
				code, out := call(cfg, d, []string{op, "objective"}, frame("objective", input))
				if code != 1 || out != "refused worktree\n" {
					t.Fatalf("bad location evidence accepted or objective accessed first: %d %q", code, out)
				}
				if before != snapshot(t, cfg.roots) {
					t.Fatal("invalid objective location wrote")
				}
			})
		}
	}
}

func TestObjectiveRequiresPreparedLock(t *testing.T) {
	for _, op := range []string{"prepare", "check"} {
		t.Run(op, func(t *testing.T) {
			cfg, d, _, calls := preparationFixture(t)
			prepareWorktree(t, cfg, d)
			must(t, os.Remove(filepath.Join(cfg.roots, ".prepare.lock")))
			input := []byte("synthetic objective marker\n")
			if op == "check" {
				input = nil
			}
			before := snapshot(t, cfg.roots)
			count := len(*calls)
			code, out := call(cfg, d, []string{op, "objective"}, frame("objective", input))
			if code != 1 || out != "refused destination\n" || len(*calls) != count || before != snapshot(t, cfg.roots) {
				t.Fatalf("objective operation repaired missing P2 lock: %d %q", code, out)
			}
		})
	}
}

func TestPreparationGitLocationBinding(t *testing.T) {
	cfg, d, _, calls := preparationFixture(t)
	prepareWorktree(t, cfg, d)
	code, out := call(cfg, d, worktreeArgs("check"), frame("worktree", nil))
	if code != 0 {
		t.Fatalf("check worktree: %d %q", code, out)
	}
	for _, op := range []string{"prepare", "check"} {
		input := []byte("synthetic objective marker\n")
		if op == "check" {
			input = nil
		}
		code, out = call(cfg, d, []string{op, "objective"}, frame("objective", input))
		if code != 0 {
			t.Fatalf("%s objective: %d %q", op, code, out)
		}
	}
	repo := filepath.Join(cfg.roots, repositoryName)
	wt := filepath.Join(cfg.roots, worktreeName)
	gitdir := filepath.Join(repo, "worktrees", worktreeName)
	for _, c := range *calls {
		switch {
		case slices.Contains(c.args, "init"):
			if c.args[len(c.args)-1] != repo {
				t.Fatal("initialization lacks explicit destination")
			}
		case slices.Contains(c.args, "bundle"), slices.Contains(c.args, "fetch"), slices.Contains(c.args, "add"):
			if !slices.Contains(c.args, "--git-dir="+repo) {
				t.Fatal("preparation lacks explicit repository")
			}
		default:
			if !slices.Contains(c.args, "--git-dir="+gitdir) {
				t.Fatal("readback relies on repository discovery")
			}
			// Only the canonical location/config probes deliberately leave the
			// worktree unset, to inspect Git's own view before accepting it.
			locationProbe := slices.Contains(c.args, "--show-toplevel") || slices.Contains(c.args, "--absolute-git-dir") || slices.Contains(c.args, "--git-common-dir") || slices.Contains(c.args, "core.worktree")
			if !locationProbe && !slices.Contains(c.args, "--work-tree="+wt) {
				t.Fatal("state/objective readback lacks explicit worktree")
			}
		}
	}
}
