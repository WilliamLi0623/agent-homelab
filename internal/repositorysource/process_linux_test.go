//go:build linux

package repositorysource

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
)

type resourceCensusFS struct {
	fs.FS
	reads  map[string]int
	change func(string, int, []byte) ([]byte, error)
}

func (p *resourceCensusFS) ReadFile(path string) ([]byte, error) {
	p.reads[path]++
	data, err := fs.ReadFile(p.FS, path)
	if err != nil {
		return nil, err
	}
	return p.change(path, p.reads[path], data)
}

func TestResourceTaskCensusRequiresStableEvidence(t *testing.T) {
	t.Parallel()
	stat := func(pid, group, threads int, state string, start int) []byte {
		fields := strings.Split("Z 1 42 0 0 0 0 0 0 0 0 0 0 0 0 0 0 2 0 123", " ")
		fields[0], fields[2], fields[17], fields[19] = state, strconv.Itoa(group), strconv.Itoa(threads), strconv.Itoa(start)
		return []byte(fmt.Sprintf("%d (synthetic (task)) %s\n", pid, strings.Join(fields, " ")))
	}
	for _, test := range []string{"terminal", "absent", "live", "unknown_state", "missing_stat", "missing_process_stat", "malformed", "foreign_group", "foreign_pid", "missing_leader", "incomplete_count", "unreadable", "new_task", "reused_task", "reused_leader"} {
		t.Run(test, func(t *testing.T) {
			m := fstest.MapFS{
				"42/stat":         {Data: stat(42, 42, 2, "Z", 123)},
				"42/task/42/stat": {Data: stat(42, 42, 2, "Z", 123)},
				"42/task/43":      {Mode: fs.ModeDir | 0500},
				"42/task/43/stat": {Data: stat(43, 42, 2, "Z", 124)},
			}
			if test == "absent" {
				m = fstest.MapFS{}
			}
			p := &resourceCensusFS{FS: m, reads: map[string]int{}}
			p.change = func(path string, read int, data []byte) ([]byte, error) {
				if path == "42/stat" && test == "missing_process_stat" {
					return nil, fs.ErrNotExist
				}
				if path == "42/stat" && test == "reused_leader" && read > 1 {
					return stat(42, 42, 2, "Z", 125), nil
				}
				if path != "42/task/43/stat" {
					return data, nil
				}
				switch test {
				case "live":
					return stat(43, 42, 2, "S", 124), nil
				case "unknown_state":
					return stat(43, 42, 2, "?", 124), nil
				case "missing_stat":
					return nil, fs.ErrNotExist
				case "malformed":
					return []byte("43 (short) Z"), nil
				case "foreign_group":
					return stat(43, 99, 2, "Z", 124), nil
				case "foreign_pid":
					return stat(44, 42, 2, "Z", 124), nil
				case "unreadable":
					return nil, fs.ErrPermission
				case "new_task":
					m["42/task/44/stat"] = &fstest.MapFile{Data: stat(44, 42, 3, "S", 125)}
				case "reused_task":
					if read > 1 {
						return stat(43, 42, 2, "Z", 125), nil
					}
				}
				return data, nil
			}
			if test == "missing_leader" {
				delete(m, "42/task/42/stat")
				m["42/stat"].Data = stat(42, 42, 1, "Z", 123)
				m["42/task/43/stat"].Data = stat(43, 42, 1, "Z", 124)
			}
			if test == "incomplete_count" {
				m["42/stat"].Data = stat(42, 42, 3, "Z", 123)
			}
			want := test == "terminal" || test == "absent"
			if got := resourceGroupStoppedIn(p, 42); got != want {
				t.Fatalf("stopped=%v want=%v", got, want)
			}
		})
	}
}

func TestZombieLeaderIsNotAStoppedProcessGroup(t *testing.T) {
	t.Parallel()
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Fatal("zombie-leader regression requires a C compiler")
	}
	dir := t.TempDir()
	source, binary := filepath.Join(dir, "zombie.c"), filepath.Join(dir, "zombie")
	const program = `
#include <pthread.h>
#include <sys/syscall.h>
#include <unistd.h>
static pthread_barrier_t ready;
static void *live(void *unused) {
    pthread_barrier_wait(&ready);
    for (;;) pause();
    return 0;
}
int main(void) {
    pthread_t thread;
    if (pthread_barrier_init(&ready, 0, 2)) return 10;
    if (pthread_create(&thread, 0, live, 0)) return 11;
    pthread_barrier_wait(&ready);
    syscall(SYS_exit, 0);
    return 12;
}
`
	if err := os.WriteFile(source, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	compile := exec.Command(cc, "-pthread", "-o", binary, source)
	compile.Env = []string{"PATH=/usr/bin:/bin", "TMPDIR=" + dir, "LANG=C"}
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("compile fixture: %v %s", err, out)
	}
	cmd := exec.Command(binary)
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	t.Cleanup(func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	base := filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid))
	// Independent fixture oracle: require a Z leader and a nonterminal sibling
	// before asking the production predicate. SIGKILL + Wait below owns cleanup.
	state := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		end := strings.LastIndexByte(string(raw), ')')
		if end < 0 {
			return ""
		}
		fields := strings.Fields(string(raw[end+1:]))
		if len(fields) == 0 {
			return ""
		}
		return fields[0]
	}
	ready := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tasks, err := os.ReadDir(filepath.Join(base, "task"))
		if err != nil {
			t.Fatal(err)
		}
		if state(filepath.Join(base, "stat")) == "Z" {
			for _, task := range tasks {
				if task.Name() == strconv.Itoa(cmd.Process.Pid) {
					continue
				}
				st := state(filepath.Join(base, "task", task.Name(), "stat"))
				ready = ready || st == "S" || st == "R"
			}
		}
		if ready {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if !ready {
		t.Fatal("fixture never reached zombie leader with a live sibling")
	}
	if resourceGroupStopped(cmd.Process.Pid) {
		t.Error("zombie leader incorrectly proved the live thread group stopped")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	reaped = true
	if !resourceGroupStopped(cmd.Process.Pid) {
		t.Fatal("terminated and reaped group not recognized")
	}
}

func fakeBinary(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "synthetic-git")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckoutWithoutAttributesDoesNotRequireAttrSourceOption(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	realGit := "'" + strings.ReplaceAll(policy.GitBinary, "'", "'\\''") + "'"
	policy.GitBinary = fakeBinary(t, "for argument in \"$@\"; do\n  case \"$argument\" in --attr-source=*) exit 91;; esac\ndone\nexec "+realGit+" \"$@\"")
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal("unchanged raw representation refused", err)
	}
	dest := filepath.Join(t.TempDir(), "checkout")
	if err := resolver.Checkout(context.Background(), pin, dest); err != nil {
		t.Fatal("attribute-free checkout requires a newer Git option", err)
	}
	if got := gitFixture(t, dest, "rev-parse", "HEAD"); got != pin.CommitSHA {
		t.Fatal("checkout changed pin")
	}
	assertNoSourceReservations(t, policy.ScratchRoot)
}

func TestCommandEnvironmentIsExplicitAndDiagnosticsAreRedacted(t *testing.T) {
	_, policy, _, _ := setupSource(t)
	policy.GitBinary = fakeBinary(t, `[ -z "${GIT_SSH_COMMAND+x}" ] || exit 80
[ -z "${SSH_AUTH_SOCK+x}" ] || exit 81
[ -z "${OPENAI_API_KEY+x}" ] || exit 82
[ -z "${PVE_TOKEN+x}" ] || exit 83
[ -z "${GIT_CONFIG_COUNT+x}" ] || exit 84
[ "$REPOSITORY_FIXTURE_TOKEN" = "synthetic-helper-value" ] || exit 85
[ -n "$GIT_ASKPASS" ] || exit 86
printf 'isolated'`)
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GIT_SSH_COMMAND", "SSH_AUTH_SOCK", "OPENAI_API_KEY", "PVE_TOKEN", "GIT_CONFIG_COUNT"} {
		t.Setenv(key, "synthetic-ambient-value")
	}
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.releaseScratch(scratch)
	source := Source{Transport: "https", Location: "https://example.invalid/repository", Credentials: &CredentialAdapter{AskPassPath: "/bin/false", Env: map[string]string{"REPOSITORY_FIXTURE_TOKEN": "synthetic-helper-value"}}}
	out, err := resolver.run(context.Background(), scratch, source, scratch, "--version")
	if err != nil || out != "isolated" {
		t.Fatalf("isolated command environment failed: %v", err)
	}
	policy.GitBinary = fakeBinary(t, `printf 'https://user:synthetic-credential@example.invalid/private\n' >&2
exit 1`)
	resolver, err = New(policy)
	if err != nil {
		t.Fatal(err)
	}
	_, err = resolver.run(context.Background(), scratch, source, scratch, "--version")
	if err == nil || strings.Contains(err.Error(), "synthetic-credential") || strings.Contains(err.Error(), "example.invalid") {
		t.Fatal("source diagnostics were exposed")
	}
}

func TestCommandOutputIsBounded(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	policy.GitBinary = fakeBinary(t, `/usr/bin/head -c 131072 /dev/zero`)
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	scratch, err := resolver.scratch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer resolver.releaseScratch(scratch)
	_, err = resolver.run(context.Background(), scratch, Source{Transport: "file"}, scratch, "--version")
	if err == nil || !strings.Contains(err.Error(), "output exceeded limit") {
		t.Fatalf("unbounded output accepted: %v", err)
	}
}

func TestTimeoutKillsDescendantProcessGroupAndRemovesScratch(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// Fixture paths are quoted; no repository or task text is executed as a shell command.
	quoted := "'" + strings.ReplaceAll(pidFile, "'", "'\\''") + "'"
	policy.GitBinary = fakeBinary(t, "/bin/sleep 30 &\nchild=$!\nprintf '%s' \"$child\" > "+quoted+"\nwait \"$child\"")
	policy.Timeout = 150 * time.Millisecond
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err = resolver.Resolve(context.Background(), "example/repository", "main")
	if err == nil || time.Since(started) > 3*time.Second {
		t.Fatalf("command did not terminate within bound: %v", err)
	}
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		status, readErr := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
		if os.IsNotExist(readErr) || strings.Contains(string(status), "State:\tZ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("descendant survived cancelled source command")
		}
		time.Sleep(10 * time.Millisecond)
	}
	entries, err := os.ReadDir(policy.ScratchRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "repository-source-") {
			t.Fatal("cancelled resolution retained scratch")
		}
	}
}

func TestRefMovementBetweenAdvertisementAndFetchKeepsAdvertisedPin(t *testing.T) {
	t.Parallel()
	_, policy, repo, sha := setupSource(t)
	tree := gitFixture(t, repo, "mktree")
	next := gitFixture(t, repo, "commit-tree", tree, "-p", sha, "-m", "move during resolution")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }
	realGit := policy.GitBinary
	policy.GitBinary = fakeBinary(t, "advertisement=0\nfor argument in \"$@\"; do\n  [ \"$argument\" != ls-remote ] || advertisement=1\ndone\n"+quote(realGit)+" \"$@\" || exit $?\nif [ \"$advertisement\" = 1 ]; then\n  "+quote(realGit)+" --git-dir="+quote(repo)+" update-ref refs/heads/main "+quote(next)+"\nfi")
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := resolver.Resolve(context.Background(), "example/repository", "main")
	if err != nil {
		t.Fatal(err)
	}
	if pin.CommitSHA != sha {
		t.Fatalf("resolved moved tip %s instead of advertised commit %s", pin.CommitSHA, sha)
	}
	if actual := gitFixture(t, repo, "rev-parse", "refs/heads/main"); actual != next {
		t.Fatal("fixture did not move the remote ref")
	}
}
