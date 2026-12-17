//go:build linux

package repositorysource

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// oldGit wraps the real Git and behaves like Git 2.39 for the one global
// option this package needs: "unknown option" on stderr and exit 129.
func oldGit(t *testing.T, realGit, version string) string {
	t.Helper()
	quoted := "'" + strings.ReplaceAll(realGit, "'", "'\\''") + "'"
	return fakeBinary(t, `for argument in "$@"; do
  case "$argument" in
    --attr-source=*) echo "unknown option: $argument" >&2; exit 129;;
    version|--version) echo "git version `+version+`"; exit 0;;
  esac
done
exec `+quoted+` "$@"`)
}

func attributesFixture(t *testing.T, repo string) string {
	t.Helper()
	for _, file := range []struct{ name, data string }{{".gitattributes", "*.sh text eol=lf\n"}, {"a.sh", "echo\n"}, {"b.txt", "plain\n"}} {
		path := filepath.Join(t.TempDir(), "blob")
		if err := os.WriteFile(path, []byte(file.data), 0600); err != nil {
			t.Fatal(err)
		}
		blob := gitFixture(t, repo, "hash-object", "-w", "--no-filters", path)
		gitFixture(t, repo, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+file.name)
	}
	tree := gitFixture(t, repo, "write-tree")
	commit := gitFixture(t, repo, "commit-tree", tree, "-m", "attributes fixture")
	gitFixture(t, repo, "update-ref", "refs/heads/main", commit)
	return commit
}

func requireFailure(t *testing.T, err error, stage, class string, code int) {
	t.Helper()
	f, ok := DescribeFailure(err)
	if !ok || f.Stage != stage || f.Class != class || f.ExitCode != code {
		t.Fatalf("failure = %+v %v (err %v), want %s/%s:%d", f, ok, err, stage, class, code)
	}
}

// The S9 incident: a Git without --attr-source fails mid-setup. The failure is
// still a resource refusal (no weaker check), and it is now classified.
func TestOldGitAttrSourceIsClassifiedToolUnsupported(t *testing.T) {
	t.Parallel()
	_, policy, repo, _ := setupSource(t)
	commit := attributesFixture(t, repo)
	policy.GitBinary = oldGit(t, policy.GitBinary, "2.39.5")
	resolver, err := New(policy)
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin{Repository: "example/repository", RepositoryIdentity: identity(policy.Repositories["example/repository"]), CanonicalRef: "refs/heads/main", CommitSHA: commit, ObjectFormat: "sha1"}
	dest := filepath.Join(t.TempDir(), "checkout")
	err = resolver.Checkout(context.Background(), pin, dest)
	if !errors.Is(err, errResource) {
		t.Fatal("unsupported Git did not fail closed", err)
	}
	requireFailure(t, err, "source.budget", "tool_unsupported:git", 0)
	if strings.Contains(err.Error(), "unknown option") || strings.Contains(err.Error(), commit) {
		t.Fatal("Git diagnostics leaked into the error")
	}
	if _, statErr := os.Lstat(dest); !os.IsNotExist(statErr) {
		t.Fatal("refused checkout created a destination")
	}
}

func TestSetupFailuresAreClassifiedByStage(t *testing.T) {
	t.Parallel()
	resolver, policy, _, sha := setupSource(t)
	pin := Pin{Repository: "example/repository", RepositoryIdentity: identity(policy.Repositories["example/repository"]), CanonicalRef: "refs/heads/main", CommitSHA: sha, ObjectFormat: "sha1"}

	denied := pin
	denied.Repository = "example/other"
	requireFailure(t, resolver.Checkout(context.Background(), denied, filepath.Join(t.TempDir(), "x")), "source.policy", "denied", 0)

	requireFailure(t, resolver.Checkout(context.Background(), pin, t.TempDir()), "workspace", "invalid", 0)

	missing := pin
	missing.CommitSHA = strings.Repeat("1", 40)
	err := resolver.Checkout(context.Background(), missing, filepath.Join(t.TempDir(), "missing"))
	f, ok := DescribeFailure(err)
	if !ok || f.Stage != "source.fetch" || f.Class != "git_exit" || f.ExitCode < 1 || f.ExitCode > 255 {
		t.Fatalf("missing commit failure = %+v %v", f, ok)
	}

	slow := policy
	slow.ScratchRoot = privateScratchRoot(t)
	slow.GitBinary = fakeBinary(t, "exec /bin/sleep 30")
	slow.Timeout = 150 * time.Millisecond
	r2, err := New(slow)
	if err != nil {
		t.Fatal(err)
	}
	requireFailure(t, r2.Checkout(context.Background(), pin, filepath.Join(t.TempDir(), "slow")), "source.fetch", "timeout", 0)

	if _, ok := DescribeFailure(errors.New("unrelated")); ok {
		t.Fatal("unclassified error described")
	}
}

func TestCheckToolsAcceptsCapableGit(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	if !gitSupportsAttrSource(t, policy.GitBinary) {
		t.Skip("host Git is older than " + MinimumGitVersion + "; --attr-source capability cannot be proven here")
	}
	if err := CheckTools(context.Background(), policy); err != nil {
		t.Fatal("capable Git refused", err)
	}
}

func TestCheckToolsRejectsUnsupportedGit(t *testing.T) {
	t.Parallel()
	_, policy, _, _ := setupSource(t)
	realGit := policy.GitBinary
	for _, tc := range []struct{ name, git string }{
		{"old_version", oldGit(t, realGit, "2.39.5")},
		{"new_version_without_option", oldGit(t, realGit, "2.45.0")},
		{"unparseable_version", fakeBinary(t, `echo "something else"`)},
		// Claims a new version and accepts the option but ignores it: the
		// probe must observe the pinned attributes actually applied.
		{"option_ignored", fakeBinary(t, `for argument in "$@"; do
  shift
  case "$argument" in
    --attr-source=*) ;;
    version) echo "git version 2.45.0"; exit 0;;
    *) set -- "$@" "$argument";;
  esac
done
exec '`+strings.ReplaceAll(realGit, "'", "'\\''")+`' "$@"`)},
		{"exit_failure", fakeBinary(t, "exit 1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := policy
			p.GitBinary = tc.git
			requireFailure(t, CheckTools(context.Background(), p), "tools", "tool_unsupported:git", 0)
		})
	}
	p := policy
	p.GitBinary = filepath.Join(t.TempDir(), "missing-git")
	requireFailure(t, CheckTools(context.Background(), p), "tools", "tool_unsupported:git", 0)
	p = policy
	p.ResourceLimiterBinary = filepath.Join(t.TempDir(), "missing-prlimit")
	requireFailure(t, CheckTools(context.Background(), p), "tools", "tool_unsupported:prlimit", 0)
}

func TestParseGitVersion(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{
		"git version 2.41.0\n":                    true,
		"git version 2.53.0":                      true,
		"git version 3.0.0":                       true,
		"git version 2.39.5\n":                    false,
		"git version 2.40.1.windows.1":            false,
		"git version 2.45.1 (Apple Git-1)":        true,
		"git version 2.41.0.rc1":                  true,
		"git version two":                         false,
		"":                                        false,
		"git version 2":                           false,
		"fatal: git version 9.9.9 is a lie\ngit ": false,
	} {
		if got := gitVersionSupported(in); got != want {
			t.Errorf("%q -> %v, want %v", in, got, want)
		}
	}
}

func gitSupportsAttrSource(t *testing.T, git string) bool {
	t.Helper()
	out, err := exec.Command(git, "version").Output()
	return err == nil && gitVersionSupported(string(out))
}
