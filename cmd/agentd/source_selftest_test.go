//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

type selfTestFixture struct {
	policyFile, source, commit string
	policy                     map[string]any
}

// newSelfTestFixture builds a local mirror with .gitattributes (so the
// attribute-pinned path is exercised) and a private policy file.
func newSelfTestFixture(t *testing.T, git string, timeout time.Duration) selfTestFixture {
	t.Helper()
	source := filepath.Join(t.TempDir(), "mirror")
	if e := os.Mkdir(source, 0700); e != nil {
		t.Fatal(e)
	}
	controlGit(t, source, "", "init", "--template=", ".")
	attrs := controlGit(t, source, "*.sh text eol=lf\n", "hash-object", "-w", "--stdin")
	readme := controlGit(t, source, "readme\n", "hash-object", "-w", "--stdin")
	tree := controlGit(t, source, "100644 blob "+attrs+"\t.gitattributes\n100644 blob "+readme+"\tREADME.md\n", "mktree")
	commit := controlGit(t, source, "fixture\n", "commit-tree", tree)
	controlGit(t, source, "", "update-ref", "refs/heads/main", commit)
	controlGit(t, source, "", "symbolic-ref", "HEAD", "refs/heads/main")
	f := selfTestFixture{source: source, commit: commit}
	f.policy = map[string]any{"GitBinary": git, "ScratchRoot": privateControlDir(t), "Timeout": int64(timeout), "Repositories": map[string]any{"example/project": map[string]any{"Transport": "file", "Location": source, "AllowFile": true}}}
	f.policyFile = writeSelfTestPolicy(t, f.policy)
	return f
}

func writeSelfTestPolicy(t *testing.T, policy any) string {
	t.Helper()
	raw, e := json.Marshal(policy)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(privateControlDir(t), "policy.json")
	if e = os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	return path
}

func runSelfTest(t *testing.T, policyFile, repository, commit string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	code := sourceSelfTest(context.Background(), &out, selfTestOptions{policyFile: policyFile, repository: repository, commit: commit, policyOwner: uint32(os.Geteuid())})
	return out.String(), code
}

var passLine = regexp.MustCompile(`^self-test: pass source_checkout [0-9]+\.[0-9]{3}\n$`)

func TestSelfTestPassesOnSyntheticMirror(t *testing.T) {
	f := newSelfTestFixture(t, "/usr/bin/git", 0)
	out, code := runSelfTest(t, f.policyFile, "example/project", f.commit)
	if code != 0 || !passLine.MatchString(out) {
		t.Fatalf("code=%d out=%q", code, out)
	}
	assertSelfTestQuiet(t, out, f)
	entries, e := os.ReadDir(os.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "agentd-self-test-") {
			t.Fatal("self-test left its temporary attempt directory behind")
		}
	}
}

func assertSelfTestQuiet(t *testing.T, out string, f selfTestFixture) {
	t.Helper()
	for _, secret := range []string{f.source, f.policyFile, "/", "http", "fatal", "unknown option"} {
		if secret == "/" {
			if strings.Contains(strings.SplitN(out, " ", 3)[2], "/") && !strings.HasPrefix(out, "self-test: fail ") {
				t.Fatalf("path-like text printed: %q", out)
			}
			continue
		}
		if strings.Contains(out, secret) {
			t.Fatalf("output leaks %q: %q", secret, out)
		}
	}
}

func TestSelfTestFailureReasonsAreEnumerated(t *testing.T) {
	oldGit := filepath.Join(t.TempDir(), "git")
	if e := os.WriteFile(oldGit, []byte("#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --attr-source=*) echo \"unknown option: $a\" >&2; exit 129;; version) echo 'git version 2.39.5'; exit 0;; esac; done\nexec /usr/bin/git \"$@\"\n"), 0700); e != nil {
		t.Fatal(e)
	}
	// Passes the preflight, then hangs at the first source command.
	slowGit := filepath.Join(t.TempDir(), "git")
	if e := os.WriteFile(slowGit, []byte("#!/bin/sh\nfor a in \"$@\"; do [ \"$a\" = fetch ] && exec /bin/sleep 30; done\nexec /usr/bin/git \"$@\"\n"), 0700); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		name, git, repository, commit, want string
		timeout                             time.Duration
		policy                              func(f selfTestFixture) string
	}{
		{name: "old_git", git: oldGit, repository: "example/project", want: "tools/tool_unsupported:git"},
		{name: "missing_commit", git: "/usr/bin/git", repository: "example/project", commit: strings.Repeat("1", 40), want: "source.fetch/git_exit:"},
		{name: "repository_not_in_policy", git: "/usr/bin/git", repository: "example/other", want: "source.policy/denied"},
		{name: "malformed_commit", git: "/usr/bin/git", repository: "example/project", commit: "main", want: "source.policy/invalid"},
		{name: "timeout", git: slowGit, repository: "example/project", timeout: 300 * time.Millisecond, want: "source.fetch/timeout"},
		{name: "policy_unknown_field", git: "/usr/bin/git", repository: "example/project", want: "source.policy/invalid", policy: func(f selfTestFixture) string {
			p := map[string]any{}
			for k, v := range f.policy {
				p[k] = v
			}
			p["Extra"] = true
			return writeSelfTestPolicy(t, p)
		}},
		{name: "policy_unreadable", git: "/usr/bin/git", repository: "example/project", want: "source.policy/invalid", policy: func(selfTestFixture) string {
			return filepath.Join(t.TempDir(), "absent.json")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSelfTestFixture(t, tc.git, tc.timeout)
			commit := f.commit
			if tc.commit != "" {
				commit = tc.commit
			}
			file := f.policyFile
			if tc.policy != nil {
				file = tc.policy(f)
			}
			started := time.Now()
			out, code := runSelfTest(t, file, tc.repository, commit)
			if code == 0 || !strings.HasPrefix(out, "self-test: fail "+tc.want) || !strings.HasSuffix(out, "\n") || strings.Count(out, "\n") != 1 {
				t.Fatalf("code=%d out=%q want reason %s", code, out, tc.want)
			}
			if tc.name == "timeout" && time.Since(started) > 10*time.Second {
				t.Fatal("self-test ignored the policy timeout")
			}
			assertSelfTestQuiet(t, out, f)
		})
	}
}

func TestSelfTestFlagsRefuseNormalOperation(t *testing.T) {
	for _, args := range [][]string{
		{"-self-test-source", "/x", "-self-test-repository", "r", "-self-test-commit", strings.Repeat("a", 40), "-listen", "127.0.0.1:0"},
		{"-self-test-source", "/x", "-self-test-repository", "r", "-self-test-commit", strings.Repeat("a", 40), "-codex", "/bin/true"},
		{"-self-test-source", "/x"},
		{"-self-test-repository", "r", "-self-test-commit", strings.Repeat("a", 40)},
	} {
		_, selfTest, err := parseFlags(args)
		if err == nil || selfTest {
			t.Fatalf("%v accepted", args)
		}
	}
	opts, selfTest, err := parseFlags([]string{"-self-test-source", "/p", "-self-test-repository", "r", "-self-test-commit", "c"})
	if err != nil || !selfTest || opts.selfTest.policyFile != "/p" || opts.selfTest.repository != "r" || opts.selfTest.commit != "c" || opts.selfTest.policyOwner != 0 {
		t.Fatalf("valid self-test flags refused: %v %+v", err, opts)
	}
	opts, selfTest, err = parseFlags([]string{"-listen", "127.0.0.1:0"})
	if err != nil || selfTest || opts.listen != "127.0.0.1:0" || opts.codex != "codex" {
		t.Fatal("normal flags changed", err)
	}
}
