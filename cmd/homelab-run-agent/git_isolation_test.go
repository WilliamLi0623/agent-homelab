package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Include Git's local-env-vars plus discovery, config, template and object-format
// controls. The production boundary must exclude every ambient GIT_* name, not
// just those exercised by the original GIT_COMMON_DIR reproduction.
var repositorySelectionNames = []string{
	"GIT_DIR", "GIT_DIR_AND_WORK_TREE", "GIT_WORK_TREE", "GIT_COMMON_DIR",
	"GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_NAMESPACE", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM",
	"GIT_CONFIG", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM",
	"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE", "GIT_SHALLOW_FILE", "GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE",
	"GIT_PREFIX", "GIT_TEMPLATE_DIR", "GIT_DEFAULT_HASH", "GIT_DEFAULT_REF_FORMAT",
	"GIT_EXEC_PATH", "HOME", "XDG_CONFIG_HOME",
}

func injectRepositorySelection(t *testing.T, name, work string) {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "config")
	// This would change init's object format or make live queries fail if read.
	if err := os.WriteFile(config, []byte("[core]\n bare = true\n[extensions]\n objectFormat = sha256\n[init]\n defaultBranch = ambient\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(work, ".git")
	value := map[string]string{
		"GIT_DIR": gitDir, "GIT_WORK_TREE": work, "GIT_COMMON_DIR": gitDir,
		"GIT_INDEX_FILE":                   filepath.Join(gitDir, "index"),
		"GIT_OBJECT_DIRECTORY":             filepath.Join(gitDir, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES": filepath.Join(gitDir, "objects"),
		"GIT_NAMESPACE":                    "synthetic", "GIT_CEILING_DIRECTORIES": filepath.Dir(work),
		"GIT_DISCOVERY_ACROSS_FILESYSTEM": "0", "GIT_CONFIG": config,
		"GIT_CONFIG_GLOBAL": config, "GIT_CONFIG_SYSTEM": config, "GIT_CONFIG_NOSYSTEM": "0",
		"GIT_CONFIG_PARAMETERS":  "'core.bare=true' 'extensions.objectFormat=sha256'",
		"GIT_IMPLICIT_WORK_TREE": "0", "GIT_GRAFT_FILE": config, "GIT_SHALLOW_FILE": config,
		"GIT_NO_REPLACE_OBJECTS": "1", "GIT_REPLACE_REF_BASE": "refs/synthetic/",
		"GIT_PREFIX": "synthetic/", "GIT_TEMPLATE_DIR": dir,
		"GIT_DEFAULT_HASH": "sha256", "GIT_DEFAULT_REF_FORMAT": "reftable", "GIT_EXEC_PATH": dir,
	}[name]
	switch name {
	case "GIT_DIR_AND_WORK_TREE":
		t.Setenv("GIT_DIR", gitDir)
		t.Setenv("GIT_WORK_TREE", work)
		return
	case "GIT_CONFIG_COUNT":
		t.Setenv("GIT_CONFIG_COUNT", "2")
		t.Setenv("GIT_CONFIG_KEY_0", "core.bare")
		t.Setenv("GIT_CONFIG_VALUE_0", "true")
		t.Setenv("GIT_CONFIG_KEY_1", "extensions.objectFormat")
		t.Setenv("GIT_CONFIG_VALUE_1", "sha256")
		return
	case "HOME":
		if err := os.Rename(config, filepath.Join(dir, ".gitconfig")); err != nil {
			t.Fatal(err)
		}
		value = dir
	case "XDG_CONFIG_HOME":
		if err := os.Mkdir(filepath.Join(dir, "git"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(config, filepath.Join(dir, "git", "config")); err != nil {
			t.Fatal(err)
		}
		value = dir
	}
	if value == "" {
		t.Fatal("missing selection fixture", name)
	}
	t.Setenv(name, value)
}

type repositorySnapshot struct {
	config, index, head []byte
	refs                string
}

func snapshotRepository(t *testing.T, work string) repositorySnapshot {
	t.Helper()
	read := func(name string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(work, ".git", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	return repositorySnapshot{read("config"), read("index"), read("HEAD"), branchGit(t, work, "for-each-ref")}
}

func (before repositorySnapshot) check(t *testing.T, work string) {
	t.Helper()
	after := snapshotRepository(t, work)
	if !bytes.Equal(before.config, after.config) {
		t.Error("collection changed live repository configuration through ambient repository selection")
	}
	if !bytes.Equal(before.index, after.index) || !bytes.Equal(before.head, after.head) || before.refs != after.refs {
		t.Error("operation changed live index, HEAD or refs")
	}
	if err := fixtureGit("-C", work, "status", "--porcelain").Run(); err != nil {
		t.Error("live repository is no longer usable", err)
	}
}

// Extend TestRV9CollectRepositorySelection through the real Worker/supervisor.
// Refusal before initialization and failure during bundle publication both leave
// live configuration, refs, index and the immutable completion record unchanged.
func TestCollectionRepositorySelection(t *testing.T) {
	for _, name := range repositorySelectionNames {
		t.Run(name, func(t *testing.T) {
			for _, outcome := range []string{"success", "refused-provenance", "refused-artifact"} {
				t.Run(outcome, func(t *testing.T) {
					s, c := startFixture(t, "exit 0\n")
					if _, err := s.Start(c); err != nil {
						t.Fatal(err)
					}
					branchHarness(t, "git commit -q --allow-empty -m 'own result'")
					if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
						t.Fatal(err)
					}
					r, err := s.read(c.RunID)
					if err != nil || r.State != "finished" || r.ResultCommit == r.Base {
						t.Fatal("fixture did not finish with its own commit", err)
					}
					bundle := filepath.Join(s.runDir(c.RunID), "result.bundle")
					switch outcome {
					case "refused-provenance":
						branchGit(t, c.Worktree, "checkout", "--quiet", "--detach", "HEAD")
					case "refused-artifact":
						// A directory at the output path fails after scratch init/ref writes.
						if err := os.Mkdir(bundle, 0700); err != nil {
							t.Fatal(err)
						}
					}
					before := snapshotRepository(t, c.Worktree)
					recordBefore, err := os.ReadFile(s.recordPath(c.RunID))
					if err != nil {
						t.Fatal(err)
					}
					injectRepositorySelection(t, name, c.Worktree)
					out, collectErr := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID})
					before.check(t, c.Worktree)
					recordAfter, err := os.ReadFile(s.recordPath(c.RunID))
					if err != nil || !bytes.Equal(recordBefore, recordAfter) {
						t.Error("collection changed immutable completion record", err)
					}
					if outcome == "success" {
						var reply collection
						if collectErr != nil || json.Unmarshal([]byte(out), &reply) != nil {
							t.Fatal("collection must ignore ambient repository selection", collectErr)
						}
						if got := branchGit(t, c.Worktree, "bundle", "list-heads", bundle); got != r.ResultCommit+" "+r.Branch {
							t.Fatal("bundle did not pin the recorded result")
						}
					} else if collectErr == nil || out != "" {
						t.Fatal("refused collection returned a result")
					}
					if outcome == "refused-provenance" {
						if _, err := os.Stat(bundle); !os.IsNotExist(err) {
							t.Fatal("provenance refusal created an artifact", err)
						}
					}
					if scratch, err := filepath.Glob(filepath.Join(s.runDir(c.RunID), "collect-*")); err != nil || len(scratch) != 0 {
						t.Fatal("collection left scratch repositories", err)
					}
				})
			}
		})
	}
}

func TestLiveRepositorySelection(t *testing.T) {
	for _, name := range repositorySelectionNames {
		t.Run(name, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			foreign := t.TempDir()
			gitFixture(t, foreign)
			branchGit(t, foreign, "commit", "-q", "--allow-empty", "-m", "foreign result")
			branchGit(t, foreign, "branch", "-m", "foreign")
			base := branchGit(t, c.Worktree, "rev-parse", "HEAD")
			before, foreignBefore := snapshotRepository(t, c.Worktree), snapshotRepository(t, foreign)
			branchHarness(t, "exit 0")
			injectRepositorySelection(t, name, foreign)
			r, err := s.Start(c)
			if err != nil || r.Base != base || r.Branch != "refs/heads/run" {
				t.Fatal("start did not select the explicit live repository", err)
			}
			if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
				t.Fatal("completion did not select the explicit live repository", err)
			}
			r, err = s.read(c.RunID)
			if err != nil || r.State != "finished" || r.ResultCommit != base {
				t.Fatal("completion recorded a foreign result", err)
			}
			if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err != nil {
				t.Fatal("collection did not select the explicit live repository", err)
			}
			before.check(t, c.Worktree)
			foreignBefore.check(t, foreign)
		})
	}
}

func TestStartDoesNotDiscoverParentRepository(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	c.Worktree = filepath.Join(c.Worktree, "ordinary-directory")
	c.Request.Worktree = c.Worktree
	if err := os.Mkdir(c.Worktree, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(c); err == nil {
		t.Fatal("start discovered a parent repository instead of the requested worktree")
	}
	if _, err := os.Stat(s.leasePath(c.Worktree)); !os.IsNotExist(err) {
		t.Fatal("invalid repository acquired a writer lease", err)
	}
}

func TestCollectionLinkedWorktree(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	linked := filepath.Join(filepath.Dir(c.Worktree), "linked")
	branchGit(t, c.Worktree, "worktree", "add", "--quiet", "-b", "linked", linked)
	c.Worktree = linked
	c.Request.Worktree = linked
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	branchHarness(t, "git commit -q --allow-empty -m 'linked result'")
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal(err)
	}
	r, err := s.read(c.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err != nil {
		t.Fatal(err)
	}
	if got := branchGit(t, linked, "bundle", "list-heads", filepath.Join(s.runDir(c.RunID), "result.bundle")); got != r.ResultCommit+" refs/heads/linked" {
		t.Fatal("incorrect linked worktree bundle")
	}
}

// Inspect each actual Git launch, including variables whose effect depends on
// repository layout. Only fixed policy values may survive, never caller values.
func TestRepositoryGitLaunchBoundary(t *testing.T) {
	s, c := startFixture(t, "exit 0\n")
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	branchHarness(t, "exit 0")
	bin := t.TempDir()
	marker := filepath.Join(bin, "calls")
	script := "#!/usr/bin/python3\nimport os,sys\n" +
		"allowed = {'GIT_CONFIG_GLOBAL':'/dev/null', 'GIT_CONFIG_SYSTEM':'/dev/null', 'GIT_CONFIG_NOSYSTEM':'1', 'GIT_TERMINAL_PROMPT':'0', 'GIT_OPTIONAL_LOCKS':'0'}\n" +
		"assert {k:v for k,v in os.environ.items() if k.startswith('GIT_')} == allowed\n" +
		"assert any(a.startswith('--git-dir=') for a in sys.argv[1:])\n" +
		"with open(" + strconv.Quote(marker) + ",'a') as f: f.write('git\\n')\n" +
		"os.execv(" + strconv.Quote(realGit) + ", ['git'] + sys.argv[1:])\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range append(append([]string{}, repositorySelectionNames...), "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_FUTURE_REPOSITORY_SELECTOR") {
		if strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "synthetic-repository-selector")
		}
	}
	if _, err := s.Start(c); err != nil {
		t.Fatal("start launch boundary", err)
	}
	if err := s.Worker(c.RunID, c.Harness, c.Worktree); err != nil {
		t.Fatal("completion launch boundary", err)
	}
	if _, err := s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: c.RunID}); err != nil {
		t.Fatal("collection launch boundary", err)
	}
	calls, err := os.ReadFile(marker)
	if err != nil || strings.Count(string(calls), "git\n") != 21 {
		t.Fatal("expected all 21 start/completion/collection/verification Git launches", err)
	}
}
