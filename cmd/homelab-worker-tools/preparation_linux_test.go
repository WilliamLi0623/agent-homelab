//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestF1bKindsEnabled(t *testing.T) {
	for _, name := range []string{"sshd-activate", "worktree", "objective"} {
		k, ok := lookupKind(name)
		if !ok || !k.implemented {
			t.Errorf("%s is not implemented", name)
		}
	}
}

func TestObjectivePayload(t *testing.T) {
	for _, data := range [][]byte{[]byte("synthetic-objective-marker\n"), bytes.Repeat([]byte("a"), 16<<10)} {
		if !validatePayload("objective", data) {
			t.Error("valid objective refused")
		}
	}
	for _, data := range [][]byte{nil, []byte{0}, []byte{0xff}, []byte("x\x00y"), []byte(strings.Repeat("a", (16<<10)+1))} {
		if validatePayload("objective", data) {
			t.Error("invalid objective accepted")
		}
	}
}

func TestPrepareClassification(t *testing.T) {
	for _, args := range [][]string{
		{"prepare", "objective"},
		{"prepare", "worktree", "--bundle-effect", "slot-P1", "--base", strings.Repeat("a", 40), "--branch", "refs/heads/task"},
	} {
		if _, _, ok := classify(args); !ok {
			t.Errorf("valid preparation refused: %q", args)
		}
	}
}

const serviceOK = "LoadState=loaded\nUnitFileState=enabled\nActiveState=active\nSubState=running\nResult=success\nJob=\nMainPID=123\n"
const socketOK = "LoadState=masked\nActiveState=inactive\nJob=\n"

func sshFixture(t *testing.T, service, socket string) (config, dependencies, *[]childCommand) {
	t.Helper()
	cfg, d, dir, _ := fixture(t)
	cfg.systemctlPath = filepath.Join(dir, "fixed-systemctl")
	// Only shell builtins, no PATH access and no real systemd invocation.
	script := "#!/bin/sh\ncase \"$*\" in\n*'show ssh.service '*) printf '%s' '" + service + "';;\n*'show ssh.socket '*) printf '%s' '" + socket + "';;\nesac\n"
	must(t, os.WriteFile(cfg.systemctlPath, []byte(script), 0700))
	calls := []childCommand{}
	d.child = func(c childCommand) ([]byte, error) {
		calls = append(calls, c)
		if c.path != cfg.systemctlPath || !reflect.DeepEqual(c.env, []string{"PATH=/usr/bin:/bin", "LANG=C"}) {
			t.Fatal("wrong child boundary")
		}
		return nativeChild(c)
	}

	return cfg, d, &calls
}
func TestSshdActivation(t *testing.T) {
	for _, op := range []string{"install", "check"} {
		cfg, d, calls := sshFixture(t, serviceOK, socketOK)
		code, out := call(cfg, d, []string{op, "sshd-activate"}, frame("sshd-activate", nil))
		if code != 0 || !strings.Contains(out, "service_main_pid=123") || strings.Contains(out, "uid=") {
			t.Fatalf("%d %s", code, out)
		}
		expected := [][]string{}
		if op == "install" {
			for _, action := range []string{"unmask", "enable", "start"} {
				expected = append(expected, []string{"--no-pager", "--no-ask-password", action, "ssh.service"})
			}
		}
		expected = append(expected, []string{"--no-pager", "--no-ask-password", "show", "ssh.service", "--property=" + serviceProperties}, []string{"--no-pager", "--no-ask-password", "show", "ssh.socket", "--property=" + socketProperties})
		if len(*calls) != len(expected) {
			t.Fatal("wrong child count")
		}
		for i, c := range *calls {
			if !reflect.DeepEqual(c.args, expected[i]) {
				t.Fatalf("unexpected argv %q", c.args)
			}
		}
	}
}
func TestSshdPredicateRefusals(t *testing.T) {
	cases := []struct{ name, service, socket string }{
		{"service-load", strings.Replace(serviceOK, "loaded", "not-found", 1), socketOK},
		{"service-file", strings.Replace(serviceOK, "enabled", "disabled", 1), socketOK},
		{"service-active", strings.Replace(serviceOK, "ActiveState=active", "ActiveState=inactive", 1), socketOK},
		{"service-sub", strings.Replace(serviceOK, "running", "dead", 1), socketOK},
		{"service-result", strings.Replace(serviceOK, "success", "exit-code", 1), socketOK},
		{"service-job", strings.Replace(serviceOK, "Job=", "Job=9", 1), socketOK},
		{"service-pid", strings.Replace(serviceOK, "MainPID=123", "MainPID=0", 1), socketOK},
		{"socket-load", serviceOK, strings.Replace(socketOK, "masked", "loaded", 1)},
		{"socket-active", serviceOK, strings.Replace(socketOK, "inactive", "active", 1)},
		{"socket-job", serviceOK, strings.Replace(socketOK, "Job=", "Job=3", 1)},
		{"missing", strings.Replace(serviceOK, "Result=success\n", "", 1), socketOK},
		{"duplicate", serviceOK + "Result=success\n", socketOK},
		{"unknown", serviceOK + "Synthetic=synthetic-diagnostic-marker\n", socketOK},
		{"socket-mainpid", serviceOK, socketOK + "MainPID=0\n"},
		{"oversize", serviceOK + strings.Repeat("x", 4097), socketOK},
		{"cr", strings.Replace(serviceOK, "loaded", "loaded\r", 1), socketOK},
		{"pid-alias", strings.Replace(serviceOK, "123", "0123", 1), socketOK},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			cfg, d, _ := sshFixture(t, tt.service, tt.socket)
			code, out := call(cfg, d, []string{"check", "sshd-activate"}, frame("sshd-activate", nil))
			if code == 0 || (out != "refused predicate\n" && out != "refused child\n") {
				t.Fatalf("%d %q", code, out)
			}
		})
	}
}
func TestSshdChildFailures(t *testing.T) {
	for _, fail := range []string{"child", "not-exhausted"} {
		t.Run(fail, func(t *testing.T) {
			cfg, d, calls := sshFixture(t, serviceOK, socketOK)
			expected := "refused child\n"
			switch fail {
			case "child":
				d.child = func(childCommand) ([]byte, error) { return nil, errors.New("synthetic-marker") }
				expected = "refused child\n"
			case "not-exhausted":
				now := time.Now()
				d.now = func() time.Time { return now }
				d.sleep = func(delta time.Duration) { now = now.Add(delta) }
				d.wait = func() (bool, error) { return len(*calls) == 0, nil }
				expected = "not-exhausted\n"
			}
			code, out := call(cfg, d, []string{"install", "sshd-activate"}, frame("sshd-activate", nil))
			if code == 0 || out != expected {
				t.Fatalf("%d %q", code, out)
			}
			if fail == "not-exhausted" && len(*calls) != 1 {
				t.Fatal("second child after uncertainty")
			}
		})
	}
}

func preparationFixture(t *testing.T) (config, dependencies, string, *[]childCommand) {
	t.Helper()
	cfg, d, dir, _ := fixture(t)
	cfg.runUID, cfg.runGID = os.Getuid(), os.Getgid()
	cfg.roots = filepath.Join(dir, "roots")
	cfg.inbox = "/inbox"
	must(t, os.Mkdir(cfg.roots, 0700))
	must(t, os.Mkdir(filepath.Join(dir, "inbox"), 0755))
	d.ids = func() (int, int) { return cfg.runUID, cfg.runUID }
	d.openPreparationRoot = func(p string, uid uint32) (*os.File, error) {
		if p != cfg.roots || uid != uint32(cfg.runUID) {
			t.Fatal("wrong preparation root")
		}
		return os.Open(p)
	}
	calls := []childCommand{}
	// Absolute test-only fake git executable. Its wrapper models the filesystem
	// effects so every success/refusal can be tested without a real Git process.
	cfg.gitPath = filepath.Join(dir, "fixed-git")
	must(t, os.WriteFile(cfg.gitPath, []byte("#!/bin/sh\nexit 0\n"), 0700))
	d.child = func(c childCommand) ([]byte, error) {
		calls = append(calls, c)
		if c.path != cfg.gitPath || !reflect.DeepEqual(c.env, gitEnvironment()) {
			t.Fatal("wrong git environment")
		}
		for _, required := range []string{"core.hooksPath=/dev/null", "gc.auto=0", "maintenance.auto=false"} {
			if !slices.Contains(c.args, required) {
				t.Fatalf("missing %s", required)
			}
		}
		_, err := nativeChild(c)
		if err != nil {
			return nil, err
		}
		a := c.args
		if slices.Contains(a, "init") {
			for _, rel := range []string{repositoryName + "/objects/info", repositoryName + "/info"} {
				must(t, os.MkdirAll(filepath.Join(cfg.roots, rel), 0700))
			}
		}
		if slices.Contains(a, "worktree") && slices.Contains(a, "add") {
			gitdir := filepath.Join(cfg.roots, repositoryName, "worktrees", worktreeName)
			wt := filepath.Join(cfg.roots, worktreeName)
			must(t, os.MkdirAll(gitdir, 0700))
			must(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: "+gitdir+"\n"), 0600))
			must(t, os.WriteFile(filepath.Join(gitdir, "commondir"), []byte("../..\n"), 0600))
			must(t, os.WriteFile(filepath.Join(gitdir, "gitdir"), []byte(filepath.Join(wt, ".git")+"\n"), 0600))
		}
		for _, probe := range []string{"config", "symbolic-ref", "rev-parse", "status", "check-ignore", "ls-files"} {
			if !slices.Contains(a, probe) {
				continue
			}
			if !slices.Contains(a, "--no-optional-locks") {
				t.Fatal("readback can write index")
			}
			switch probe {
			case "config":
				return []byte("\n"), nil
			case "symbolic-ref":
				return []byte("refs/heads/task\n"), nil
			case "rev-parse":
				if slices.Contains(a, "--show-toplevel") {
					return []byte(filepath.Join(cfg.roots, worktreeName) + "\n"), nil
				}
				if slices.Contains(a, "--absolute-git-dir") {
					return []byte(filepath.Join(cfg.roots, repositoryName, "worktrees", worktreeName) + "\n"), nil
				}
				if slices.Contains(a, "--git-common-dir") {
					return []byte(filepath.Join(cfg.roots, repositoryName) + "\n"), nil
				}
				return []byte(strings.Repeat("a", 40) + "\n"), nil
			case "check-ignore":
				return []byte(objectiveName + "\n"), nil
			}
		}
		return nil, nil
	}
	must(t, os.WriteFile(filepath.Join(dir, "inbox", "slot-P1.bundle"), []byte("# v2 git bundle\n\nsynthetic-hostile-config-and-hooks"), 0644))
	return cfg, d, dir, &calls
}
func worktreeArgs(op string) []string {
	return []string{op, "worktree", "--bundle-effect", "slot-P1", "--base", strings.Repeat("a", 40), "--branch", "refs/heads/task"}
}
func prepareWorktree(t *testing.T, cfg config, d dependencies) {
	t.Helper()
	code, out := call(cfg, d, worktreeArgs("prepare"), frame("worktree", nil))
	if code != 0 {
		t.Fatalf("worktree: %d %q", code, out)
	}
}
func TestWorktreeSuccessAndReadOnlyCheck(t *testing.T) {
	cfg, d, dir, _ := preparationFixture(t)
	prepareWorktree(t, cfg, d)
	before := snapshot(t, dir)
	code, out := call(cfg, d, worktreeArgs("check"), frame("worktree", nil))
	if code != 0 || !strings.Contains(out, "head_match=true branch_match=true clean=true") {
		t.Fatalf("%d %q", code, out)
	}
	if before != snapshot(t, dir) {
		t.Fatal("check wrote")
	}
	code, _ = call(cfg, d, worktreeArgs("prepare"), frame("worktree", nil))
	if code == 0 {
		t.Fatal("repeated prepare succeeded")
	}
}
func TestPreparationArgumentRefusals(t *testing.T) {
	for _, tt := range []struct {
		index  int
		values []string
	}{
		{3, []string{"", "../slot", "a/b", "a.b", "/slot", "-slot", strings.Repeat("a", 65), "a\n"}},
		{5, []string{"HEAD", strings.Repeat("A", 40), strings.Repeat("a", 39), strings.Repeat("a", 65)}},
		{7, []string{"main", "-bad", "refs/tags/task", "refs/heads/.x", "refs/heads/a;cmd"}},
	} {
		for _, value := range tt.values {
			t.Run(fmt.Sprintf("%d-%q", tt.index, value), func(t *testing.T) {
				cfg, d, dir, calls := preparationFixture(t)
				args := worktreeArgs("prepare")
				args[tt.index] = value
				before := snapshot(t, dir)
				code, out := call(cfg, d, args, frame("worktree", nil))
				if code != 2 || out != "refused arguments\n" || len(*calls) != 0 || before != snapshot(t, dir) {
					t.Fatal("bad args reached effect")
				}
			})
		}
	}
	// Both hash widths are accepted; argv order and duplicate flags are closed.
	args := worktreeArgs("prepare")
	args[5] = strings.Repeat("b", 64)
	if _, _, ok := classify(args); !ok {
		t.Fatal("SHA-256 base refused")
	}
	for _, args := range [][]string{append(worktreeArgs("prepare"), "extra"), {"prepare", "objective", "extra"}, {"prepare", "sshd-activate"}, worktreeArgs("install")} {
		if _, _, ok := classify(args); ok {
			t.Fatal("open command inventory")
		}
	}
}
func TestPreparationIdentityAndFrameRefusals(t *testing.T) {
	for _, name := range []string{"worktree", "objective"} {
		for _, failure := range []string{"identity", "nonzero-check", "mismatch", "unknown"} {
			t.Run(name+"/"+failure, func(t *testing.T) {
				cfg, d, dir, calls := preparationFixture(t)
				args := []string{"check", name}
				if name == "worktree" {
					args = worktreeArgs("check")
				}
				input := frame(name, nil)
				expected := "refused input\n"
				switch failure {
				case "identity":
					d.ids = func() (int, int) { return cfg.runUID + 1, cfg.runUID + 1 }
					expected = "refused identity\n"
				case "nonzero-check":
					input = frame(name, []byte("x"))
				case "mismatch":
					input = frame("sshd-activate", nil)
				case "unknown":
					input = frame("unknown", nil)
				}
				before := snapshot(t, dir)
				code, out := call(cfg, d, args, input)
				if code == 0 || out != expected || len(*calls) != 0 || before != snapshot(t, dir) {
					t.Fatalf("%d %q", code, out)
				}
			})
		}
	}
}
func TestBundleRefusals(t *testing.T) {
	for _, failure := range []string{"missing", "oversize", "symlink", "hardlink", "parent-symlink", "mode"} {
		t.Run(failure, func(t *testing.T) {
			cfg, d, dir, calls := preparationFixture(t)
			p := filepath.Join(dir, "inbox", "slot-P1.bundle")
			switch failure {
			case "missing":
				must(t, os.Remove(p))
			case "oversize":
				must(t, os.Truncate(p, (64<<20)+1))
			case "symlink":
				must(t, os.Rename(p, p+".real"))
				must(t, os.Symlink(p+".real", p))
			case "hardlink":
				must(t, os.Link(p, p+".other"))
			case "parent-symlink":
				must(t, os.Rename(filepath.Dir(p), filepath.Dir(p)+"-real"))
				must(t, os.Symlink(filepath.Dir(p)+"-real", filepath.Dir(p)))
			case "mode":
				must(t, os.Chmod(p, 0664))
			}
			code, out := call(cfg, d, worktreeArgs("prepare"), frame("worktree", nil))
			if code == 0 || out != "refused bundle\n" || len(*calls) != 0 {
				t.Fatalf("%d %q", code, out)
			}
		})
	}
}
func TestWorktreeReadbackRefusals(t *testing.T) {
	for _, probe := range []string{"symbolic-ref", "rev-parse", "status"} {
		t.Run(probe, func(t *testing.T) {
			cfg, d, _, _ := preparationFixture(t)
			prepareWorktree(t, cfg, d)
			orig := d.child
			d.child = func(c childCommand) ([]byte, error) {
				if slices.Contains(c.args, probe) {
					return []byte("synthetic-wrong-value\n"), nil
				}
				return orig(c)
			}
			code, out := call(cfg, d, worktreeArgs("check"), frame("worktree", nil))
			if code == 0 || out != "refused worktree\n" {
				t.Fatal("bad readback accepted")
			}
		})
	}
}
func TestObjectiveSuccessAndReadOnlyCheck(t *testing.T) {
	cfg, d, dir, _ := preparationFixture(t)
	prepareWorktree(t, cfg, d)
	marker := []byte("synthetic-objective-marker\n")
	code, out := call(cfg, d, []string{"prepare", "objective"}, frame("objective", marker))
	if code != 0 || strings.Contains(out, string(marker)) || !strings.Contains(out, fmt.Sprintf("sha256=%x length=%d", sha256.Sum256(marker), len(marker))) {
		t.Fatalf("%d %q", code, out)
	}
	p := filepath.Join(cfg.roots, worktreeName, objectiveName)
	b, err := os.ReadFile(p)
	must(t, err)
	if !bytes.Equal(b, marker) {
		t.Fatal("wrong objective")
	}
	st, err := os.Stat(p)
	must(t, err)
	if st.Mode().Perm() != 0600 {
		t.Fatal("wrong objective mode")
	}
	b, err = os.ReadFile(filepath.Join(cfg.roots, repositoryName, "info/exclude"))
	must(t, err)
	if string(b) != "/"+objectiveName+"\n" {
		t.Fatal("not excluded")
	}
	before := snapshot(t, dir)
	code, out = call(cfg, d, []string{"check", "objective"}, frame("objective", nil))
	if code != 0 || strings.Contains(out, string(marker)) {
		t.Fatalf("%d %q", code, out)
	}
	if before != snapshot(t, dir) {
		t.Fatal("objective check wrote")
	}
	code, _ = call(cfg, d, []string{"prepare", "objective"}, frame("objective", []byte("replacement")))
	if code == 0 {
		t.Fatal("O_EXCL missing")
	}
	b, err = os.ReadFile(p)
	must(t, err)
	if !bytes.Equal(b, marker) {
		t.Fatal("objective overwritten")
	}
}
func TestObjectiveRefusals(t *testing.T) {
	for _, failure := range []string{"empty", "nul", "utf8", "oversize", "symlink", "existing", "missing-worktree", "check-symlink", "tracked", "unexcluded", "dirty"} {
		t.Run(failure, func(t *testing.T) {
			cfg, d, _, _ := preparationFixture(t)
			if failure != "missing-worktree" {
				prepareWorktree(t, cfg, d)
			}
			input := []byte("synthetic-objective-marker")
			op := "prepare"
			p := filepath.Join(cfg.roots, worktreeName, objectiveName)
			switch failure {
			case "empty":
				input = nil
			case "nul":
				input = []byte("a\x00b")
			case "utf8":
				input = []byte{255}
			case "oversize":
				input = bytes.Repeat([]byte("a"), (16<<10)+1)
			case "symlink", "check-symlink":
				must(t, os.Symlink(filepath.Join(cfg.roots, "outside"), p))
				if failure == "check-symlink" {
					op = "check"
					input = nil
				}
			case "existing":
				must(t, os.WriteFile(p, []byte("synthetic-retained"), 0600))
			case "tracked", "unexcluded", "dirty":
				orig := d.child
				d.child = func(c childCommand) ([]byte, error) {
					if failure == "tracked" && slices.Contains(c.args, "ls-files") {
						return []byte(objectiveName + "\n"), nil
					}
					if failure == "unexcluded" && slices.Contains(c.args, "check-ignore") {
						return nil, errChild
					}
					if failure == "dirty" && slices.Contains(c.args, "status") {
						return []byte("?? synthetic\n"), nil
					}
					return orig(c)
				}
			}
			code, out := call(cfg, d, []string{op, "objective"}, frame("objective", input))
			if code == 0 || strings.Contains(out, "synthetic") {
				t.Fatalf("invalid objective: %d %q", code, out)
			}
		})
	}
}
func TestBranchValidatorDoesNotDrift(t *testing.T) {
	source, err := os.ReadFile("../homelab-run-agent/output.go")
	must(t, err)
	file, err := parser.ParseFile(token.NewFileSet(), "output.go", source, 0)
	must(t, err)
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range spec.Names {
			if name.Name != "branchPattern" {
				continue
			}
			call := spec.Values[i].(*ast.CallExpr)
			lit := call.Args[0].(*ast.BasicLit)
			pattern, err := strconv.Unquote(lit.Value)
			must(t, err)
			found = true
			if pattern != preparationBranchPattern.String() {
				t.Fatal("branch grammar drift")
			}
		}
		return true
	})
	if !found {
		t.Fatal("missing run-agent validator")
	}
}
func TestRealGitPreparationAndObjective(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("real git unavailable; fake git coverage remains")
	}
	git, err = filepath.Abs(git)
	must(t, err)
	cfg, d, dir, _ := preparationFixture(t)
	// Production PrepareProcess applies umask 077 before any children. The
	// isolated source test restores the runner's umask when it finishes.
	previous := syscall.Umask(0077)
	defer syscall.Umask(previous)
	src := filepath.Join(dir, "source")
	invoke := func(args ...string) []byte {
		c := exec.Command(git, args...)
		c.Env = append(gitEnvironment(), "GIT_AUTHOR_NAME=Synthetic", "GIT_AUTHOR_EMAIL=synthetic@example.invalid", "GIT_COMMITTER_NAME=Synthetic", "GIT_COMMITTER_EMAIL=synthetic@example.invalid")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("synthetic git fixture: %v", err)
		}
		return out
	}
	invoke("-c", "init.defaultBranch=task", "init", "--template=", src)
	must(t, os.WriteFile(filepath.Join(src, "README"), []byte("synthetic source\n"), 0600))
	// A bundle can carry tracked hook/config-shaped files, but these must never
	// become Git's configuration or executable hooks in the new repository.
	must(t, os.Mkdir(filepath.Join(src, "hooks"), 0700))
	must(t, os.WriteFile(filepath.Join(src, "hooks", "post-checkout"), []byte("#!/bin/sh\nexit 97\n"), 0700))
	must(t, os.WriteFile(filepath.Join(src, "config"), []byte("[core]\n hooksPath=hooks\n"), 0600))
	invoke("-C", src, "-c", "commit.gpgsign=false", "add", ".")
	invoke("-C", src, "-c", "commit.gpgsign=false", "commit", "-m", "synthetic source")
	base := strings.TrimSpace(string(invoke("-C", src, "rev-parse", "HEAD")))
	bundle := filepath.Join(dir, "inbox", "slot-P1.bundle")
	must(t, os.Remove(bundle))
	invoke("-C", src, "bundle", "create", bundle, "HEAD")
	must(t, os.Chmod(bundle, 0644))
	cfg.gitPath = git
	d.child = func(c childCommand) ([]byte, error) {
		if c.path != git || !reflect.DeepEqual(c.env, gitEnvironment()) {
			t.Fatal("ambient git configuration")
		}
		return nativeChild(c)
	}
	args := worktreeArgs("prepare")
	args[5] = base
	code, out := call(cfg, d, args, frame("worktree", nil))
	if code != 0 {
		t.Fatalf("prepare with real git: %d %q", code, out)
	}
	args[0] = "check"
	before := snapshot(t, cfg.roots)
	code, out = call(cfg, d, args, frame("worktree", nil))
	if code != 0 {
		t.Fatalf("check with real git: %d %q", code, out)
	}
	if before != snapshot(t, cfg.roots) {
		t.Fatal("real git check wrote")
	}
	marker := []byte("synthetic real git objective marker\n")
	code, out = call(cfg, d, []string{"prepare", "objective"}, frame("objective", marker))
	if code != 0 {
		t.Fatalf("objective with real git: %d %q", code, out)
	}
	before = snapshot(t, cfg.roots)
	code, out = call(cfg, d, []string{"check", "objective"}, frame("objective", nil))
	if code != 0 || strings.Contains(out, string(marker)) {
		t.Fatalf("objective check with real git: %d %q", code, out)
	}
	if before != snapshot(t, cfg.roots) {
		t.Fatal("real objective check wrote")
	}
	status := invoke("-C", filepath.Join(cfg.roots, worktreeName), "--no-optional-locks", "status", "--porcelain")
	if len(status) != 0 {
		t.Fatal("objective visible in status")
	}
}

// Uses F1a's isolated direct/detached helpers to create a real orphan from a
// systemctl stand-in. The tool must stop before enable/start/readback and the
// supervisor releases and reaps the orphan even after the tool exits.
func TestSshdRealOrphan(t *testing.T) {
	switch os.Getenv("HWT_SSHD_ORPHAN") {
	case "tool":
		cfg, d, _ := sshFixture(t, serviceOK, socketOK)
		cfg.reapTimeout = 40 * time.Millisecond
		d.subreaper = setSubreaper
		d.wait = waitChild
		d.child = func(childCommand) ([]byte, error) {
			binary, err := os.Executable()
			if err != nil {
				return nil, err
			}
			c := exec.Command(binary, "-test.run=^TestRealOrphanedSetsidDescendant$")
			c.Env = append(os.Environ(), "HWT_TEST_PROCESS=direct")
			c.ExtraFiles = []*os.File{os.NewFile(3, "gate"), os.NewFile(4, "ready")}
			if err := c.Run(); err != nil {
				return nil, err
			}
			ready := os.NewFile(5, "ready-reader")
			var b [1]byte
			_, err = io.ReadFull(ready, b[:])
			return nil, err
		}
		code, out := call(cfg, d, []string{"install", "sshd-activate"}, frame("sshd-activate", nil))
		if code == 0 || out != "not-exhausted\n" {
			t.Fatalf("orphan: %d %q", code, out)
		}
		return
	case "supervisor":
		must(t, setSubreaper())
		gateR, gateW, err := os.Pipe()
		must(t, err)
		defer gateR.Close()
		defer gateW.Close()
		readyR, readyW, err := os.Pipe()
		must(t, err)
		defer readyR.Close()
		defer readyW.Close()
		binary, err := os.Executable()
		must(t, err)
		c := exec.Command(binary, "-test.run=^TestSshdRealOrphan$")
		c.Env = append(os.Environ(), "HWT_SSHD_ORPHAN=tool")
		c.ExtraFiles = []*os.File{gateR, readyW, readyR}
		out, childErr := c.CombinedOutput()
		must(t, gateW.Close())
		d := productionDependencies()
		if !exhaustChildren(d, 5*time.Second) {
			t.Fatal("orphan not reaped")
		}
		if childErr != nil {
			t.Fatalf("tool subprocess failed: %s", out)
		}
		return
	}
	binary, err := os.Executable()
	must(t, err)
	c := exec.Command(binary, "-test.run=^TestSshdRealOrphan$")
	c.Env = append(os.Environ(), "HWT_SSHD_ORPHAN=supervisor")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated sshd orphan: %s", out)
	}
}

func TestRepositorySafetyAndFreshness(t *testing.T) {
	for _, failure := range []string{"existing-worktree", "hooks", "alternates", "worktree-symlink", "template-content"} {
		t.Run(failure, func(t *testing.T) {
			cfg, d, dir, _ := preparationFixture(t)
			if failure == "existing-worktree" {
				must(t, os.Mkdir(filepath.Join(cfg.roots, worktreeName), 0700))
				code, _ := call(cfg, d, worktreeArgs("prepare"), frame("worktree", nil))
				if code == 0 {
					t.Fatal("existing worktree reused")
				}
				return
			}
			prepareWorktree(t, cfg, d)
			switch failure {
			case "hooks":
				must(t, os.Mkdir(filepath.Join(cfg.roots, repositoryName, "hooks"), 0700))
				must(t, os.WriteFile(filepath.Join(cfg.roots, repositoryName, "hooks/post-checkout"), []byte("synthetic hook"), 0700))
			case "alternates":
				must(t, os.WriteFile(filepath.Join(cfg.roots, repositoryName, "objects/info/alternates"), []byte("synthetic alternate"), 0600))
			case "worktree-symlink":
				must(t, os.Rename(filepath.Join(cfg.roots, worktreeName), filepath.Join(dir, "moved-worktree")))
				must(t, os.Symlink(filepath.Join(dir, "moved-worktree"), filepath.Join(cfg.roots, worktreeName)))
			case "template-content":
				must(t, os.WriteFile(filepath.Join(cfg.roots, templateName, "synthetic"), []byte("synthetic template"), 0600))
			}
			before := snapshot(t, dir)
			code, _ := call(cfg, d, worktreeArgs("check"), frame("worktree", nil))
			if code == 0 {
				t.Fatal("unsafe repository accepted")
			}
			if before != snapshot(t, dir) {
				t.Fatal("refusal mutated tree")
			}
		})
	}
}

func TestNoAmbientGitInputs(t *testing.T) {
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_GLOBAL", "GIT_DIR", "GIT_WORK_TREE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_SSH_COMMAND", "HOME", "PATH"} {
		t.Setenv(name, "synthetic-hostile-input")
	}
	cfg, d, _, _ := preparationFixture(t)
	prepareWorktree(t, cfg, d)
}

func TestSshdCheckIsReadOnly(t *testing.T) {
	cfg, d, _ := sshFixture(t, serviceOK, socketOK)
	// The fake's executable and fixed root files are also included in the
	// snapshot. No check may repair lock ownership or unit state.
	dir := filepath.Dir(cfg.systemctlPath)
	before := snapshot(t, dir)
	code, out := call(cfg, d, []string{"check", "sshd-activate"}, frame("sshd-activate", nil))
	if code != 0 || strings.Contains(out, "listener_bound=") {
		t.Fatalf("%d %q", code, out)
	}
	if before != snapshot(t, dir) {
		t.Fatal("check wrote to tree")
	}
}

func TestNativeChildOutputCap(t *testing.T) {
	// io.Copy must not bypass the capped writer via a promoted ReadFrom method.
	// os/exec copies a child's stdout from a pipe using that same interface.
	binary := filepath.Join(t.TempDir(), "fixed-output")
	must(t, os.WriteFile(binary, []byte("#!/bin/sh\nprintf '%s' '"+strings.Repeat("x", 8192)+"'\n"), 0700))
	out, err := nativeChild(childCommand{path: binary, env: []string{"LANG=C"}, bound: 32})
	if err == nil || len(out) != 0 {
		t.Fatal("native child bypassed stdout bound")
	}
}
