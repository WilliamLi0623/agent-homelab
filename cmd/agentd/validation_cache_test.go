//go:build linux

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func TestCommitControlledIsolatesValidationCachesFromWorkspace(t *testing.T) {
	t.Parallel()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		c := exec.Command(gitBin, args...)
		c.Dir = work
		c.Env = []string{
			"PATH=/usr/bin:/bin",
			"HOME=" + work,
			"GIT_AUTHOR_NAME=Fixture",
			"GIT_AUTHOR_EMAIL=fixture@example.invalid",
			"GIT_COMMITTER_NAME=Fixture",
			"GIT_COMMITTER_EMAIL=fixture@example.invalid",
		}
		out, e := c.CombinedOutput()
		if e != nil {
			t.Fatalf("git %v failed: %v: %s", args, e, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(work, "base.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "base.txt")
	run("commit", "-m", "base")
	baseSHA := run("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(work, "app.txt"), []byte("change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec := wp.Spec{
		BaseCommit:        baseSHA,
		ObjectFormat:      "sha1",
		ValidationCommand: []string{"/bin/sh", "-c", "mkdir -p \"$GOCACHE\" \"$HOME/.cache\" \"$TMPDIR\" && printf ok > \"$GOCACHE/obj\" && printf ok > \"$HOME/.cache/obj\" && printf ok > \"$TMPDIR/obj\""},
	}
	values := map[string]string{
		"CODEX_RESULT_AUTHOR_NAME":  "Fixture",
		"CODEX_RESULT_AUTHOR_EMAIL": "fixture@example.invalid",
	}
	oid, err := commitControlled(context.Background(), work, gitBin, spec, values)
	if err != nil {
		t.Fatalf("commitControlled() error = %v", err)
	}
	changed := run("diff", "--name-only", baseSHA+".."+oid)
	if changed != "app.txt" {
		t.Fatalf("committed files = %q, want only app.txt", changed)
	}
}

func TestResolveExecutableInPathAndPubCache(t *testing.T) {
	t.Parallel()
	binDir := t.TempDir()
	tool := filepath.Join(binDir, "custom-dart")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if resolved := resolveExecutableInPath("custom-dart", "/usr/bin:/bin:"+binDir); resolved != tool {
		t.Fatalf("resolveExecutableInPath() = %q, want %q", resolved, tool)
	}
	if passthrough := resolveExecutableInPath("/bin/sh", "/usr/bin"); passthrough != "/bin/sh" {
		t.Fatalf("resolveExecutableInPath(/bin/sh) = %q", passthrough)
	}
}

func TestEmberModelUsesToolLoopWithXHighEffort(t *testing.T) {
	t.Parallel()
	if !isToolLoopEnvironment([]string{"CODEX_MODEL=muse-ember-1.1"}) {
		t.Fatal("expected muse-ember-1.1 to select tool-loop runner")
	}
	effort, err := configuredReasoningEffort("muse-ember-1.1", "xhigh")
	if err != nil || effort != "xhigh" {
		t.Fatalf("configuredReasoningEffort(muse-ember-1.1) = (%q, %v), want (xhigh, nil)", effort, err)
	}
}
