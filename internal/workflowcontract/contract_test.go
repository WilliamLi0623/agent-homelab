package workflowcontract

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseStrictJSONRejectsUnknownFieldsAndPaths(t *testing.T) {
	t.Parallel()
	valid := `---
{"validation_command": ["dart", "analyze"], "profile": "worker", "toolchains": ["dart-sdk"]}
---
# Repo Workflow Notes
`
	c, err := Parse([]byte(valid))
	if err != nil {
		t.Fatalf("Parse(valid) error = %v", err)
	}
	if !slices.Equal(c.ValidationCommand, []string{"dart", "analyze"}) || c.Profile != "worker" || !slices.Equal(c.Toolchains, []string{"dart-sdk"}) {
		t.Fatalf("parsed = %+v", c)
	}

	fenced := "# Project\n```json\n{\"validation_command\": [\"go\", \"test\", \"./...\"]}\n```\n"
	if cf, err := Parse([]byte(fenced)); err != nil || !slices.Equal(cf.ValidationCommand, []string{"go", "test", "./..."}) {
		t.Fatalf("Parse(fenced) = %+v, %v", cf, err)
	}

	for _, bad := range []string{
		`{"image": "evil:latest"}`,
		`{"validation_command": ["go", "test"]} {"extra": true}`,
		"{\"toolchains\": [\"/opt/codex-toolchains/dart-sdk/bin\"]}",
		`{"profile": "gpt-6.3-astra"}`,
		"{\"validation_command\": [\"bad\x00arg\"]}",
		"not json",
	} {
		if _, err := Parse([]byte(bad)); !errors.Is(err, ErrInvalidContract) {
			t.Errorf("Parse(%q) err = %v, want ErrInvalidContract", bad, err)
		}
	}
}

func TestParseRejectsEmptyPayload(t *testing.T) {
	t.Parallel()
	if _, err := Parse([]byte("")); !errors.Is(err, ErrInvalidContract) {
		t.Fatalf("Parse(empty) err = %v, want ErrInvalidContract", err)
	}
}

func TestResolvePrecedenceAllowlistAndToolchainsFailClosed(t *testing.T) {
	t.Parallel()
	allowlistRaw := `{
  "repositories": {
    "WilliamLi0623/BoPoMoFo": {
      "default_validation_command": ["dart", "--version"],
      "allowed_validation_commands": [["dart", "analyze"], ["dart", "test"]],
      "allowed_profiles": ["worker", "worker-strong"],
      "allowed_toolchains": ["dart-sdk"]
    }
  }
}`
	allowlist, err := ParseAllowlist([]byte(allowlistRaw))
	if err != nil {
		t.Fatalf("ParseAllowlist() error = %v", err)
	}
	contract, err := Parse([]byte(`{"validation_command": ["dart", "analyze"], "profile": "worker-strong", "toolchains": ["dart-sdk"]}`))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Explicit request overrides WORKFLOW.md if allowlisted.
	res, err := Resolve("WilliamLi0623/BoPoMoFo", []string{"dart", "test"}, "worker", &contract, &allowlist, []string{"dart-sdk"})
	if err != nil {
		t.Fatalf("explicit Resolve() error = %v", err)
	}
	if res.ValidationSource != SourceRequest || !slices.Equal(res.ValidationCommand, []string{"dart", "test"}) || res.Profile != "worker" {
		t.Fatalf("explicit res = %+v", res)
	}

	// 2. WORKFLOW.md supplies command/profile/toolchain when request omits them.
	res, err = Resolve("WilliamLi0623/BoPoMoFo", nil, "", &contract, &allowlist, []string{"dart-sdk"})
	if err != nil {
		t.Fatalf("workflow Resolve() error = %v", err)
	}
	if res.ValidationSource != SourceWorkflowMD || !slices.Equal(res.ValidationCommand, []string{"dart", "analyze"}) || res.Profile != "worker-strong" {
		t.Fatalf("workflow res = %+v", res)
	}

	// 3. Controller allowlist default used when neither request nor WORKFLOW.md specifies one.
	res, err = Resolve("WilliamLi0623/BoPoMoFo", nil, "", nil, &allowlist, []string{"dart-sdk"})
	if err != nil {
		t.Fatalf("default Resolve() error = %v", err)
	}
	if res.ValidationSource != SourceControllerDefault || !slices.Equal(res.ValidationCommand, []string{"dart", "--version"}) || res.Profile != "worker" {
		t.Fatalf("default res = %+v", res)
	}

	// Unallowlisted command rejected.
	if _, err := Resolve("WilliamLi0623/BoPoMoFo", []string{"rm", "-rf", "/"}, "", nil, &allowlist, []string{"dart-sdk"}); !errors.Is(err, ErrDisallowedContract) {
		t.Fatalf("disallowed command err = %v, want ErrDisallowedContract", err)
	}
	// Missing installed toolchain fails closed.
	if _, err := Resolve("WilliamLi0623/BoPoMoFo", nil, "", &contract, &allowlist, nil); !errors.Is(err, ErrMissingToolchain) {
		t.Fatalf("missing toolchain err = %v, want ErrMissingToolchain", err)
	}
	// Unlisted repository rejected when allowlist is enforced.
	if _, err := Resolve("unknown/repo", []string{"go", "test"}, "", nil, &allowlist, nil); !errors.Is(err, ErrDisallowedContract) {
		t.Fatalf("unlisted repo err = %v, want ErrDisallowedContract", err)
	}
}

func TestReadFromBareRepoPinnedRef(t *testing.T) {
	t.Parallel()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary unavailable")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	work := filepath.Join(tmp, "work")
	bare := filepath.Join(tmp, "bare.git")
	runGit(t, tmp, gitBin, "init", "--initial-branch=main", work)
	runGit(t, work, gitBin, "config", "user.name", "Test")
	runGit(t, work, gitBin, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "NOTES.md"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, gitBin, "add", "NOTES.md")
	runGit(t, work, gitBin, "commit", "-m", "initial")
	shaNoContract := strings.TrimSpace(runGitOutput(t, work, gitBin, "rev-parse", "HEAD"))

	if err := os.WriteFile(filepath.Join(work, "WORKFLOW.md"), []byte(`{"validation_command": ["dart", "analyze"]}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, gitBin, "add", "WORKFLOW.md")
	runGit(t, work, gitBin, "commit", "-m", "add workflow contract")
	shaWithContract := strings.TrimSpace(runGitOutput(t, work, gitBin, "rev-parse", "HEAD"))

	runGit(t, tmp, gitBin, "clone", "--bare", work, bare)

	if _, found, err := ReadFromBareRepo(ctx, gitBin, bare, shaNoContract); err != nil || found {
		t.Fatalf("absent WORKFLOW.md = (%v, %v), want false/nil", found, err)
	}
	raw, found, err := ReadFromBareRepo(ctx, gitBin, bare, shaWithContract)
	if err != nil || !found {
		t.Fatalf("present WORKFLOW.md = (%v, %v)", found, err)
	}
	if c, err := Parse(raw); err != nil || !slices.Equal(c.ValidationCommand, []string{"dart", "analyze"}) {
		t.Fatalf("parsed pinned WORKFLOW.md = %+v, %v", c, err)
	}
	rawMain, foundMain, errMain := ReadFromBareRepo(ctx, gitBin, bare, "main")
	if errMain != nil || !foundMain {
		t.Fatalf("branch ref main WORKFLOW.md = (%v, %v)", foundMain, errMain)
	}
	if c, err := Parse(rawMain); err != nil || !slices.Equal(c.ValidationCommand, []string{"dart", "analyze"}) {
		t.Fatalf("parsed main WORKFLOW.md = %+v, %v", c, err)
	}
}

func TestValidateBaseRef(t *testing.T) {
	t.Parallel()
	for _, valid := range []string{
		"main",
		"refs/heads/main",
		"release/v1.2.3",
		"0123456789abcdef0123456789abcdef01234567",
		"feat/my_branch-1",
	} {
		if err := ValidateBaseRef(valid); err != nil {
			t.Errorf("ValidateBaseRef(%q) unexpected error = %v", valid, err)
		}
	}
	for _, bad := range []string{
		"",
		" main",
		"main ",
		"--output=/tmp/pwn",
		"-n",
		"refs/heads/-bad",
		"refs/heads/.hidden",
		"refs/heads/a..b",
		"main:WORKFLOW.md",
		"refs\\heads\\main",
		"main~1",
		"main^",
		"main*",
		"main?",
		"main[0]",
		"HEAD@{0}",
		"refs//main",
		"/main",
		"main/",
		"bad\x00ref",
		"bad ref",
	} {
		if err := ValidateBaseRef(bad); !errors.Is(err, ErrInvalidContract) {
			t.Errorf("ValidateBaseRef(%q) err = %v, want ErrInvalidContract", bad, err)
		}
	}
}

func TestReadFromBareRepoRejectsOptionInjection(t *testing.T) {
	t.Parallel()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary unavailable")
	}
	ctx := context.Background()
	tmp := t.TempDir()
	work := filepath.Join(tmp, "work")
	bare := filepath.Join(tmp, "bare.git")
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, tmp, gitBin, "init", "--initial-branch=main", work)
	runGit(t, work, gitBin, "config", "user.name", "Test")
	runGit(t, work, gitBin, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(work, "NOTES.md"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, gitBin, "add", "NOTES.md")
	runGit(t, work, gitBin, "commit", "-m", "initial")
	runGit(t, tmp, gitBin, "clone", "--bare", work, bare)

	target := filepath.Join(outDir, "pwn")
	_, found, err := ReadFromBareRepo(ctx, gitBin, bare, "--output="+target)
	if !errors.Is(err, ErrInvalidContract) || found {
		t.Fatalf("ReadFromBareRepo(option injection) = (%v, %v), want false/ErrInvalidContract", found, err)
	}
	for _, p := range []string{target, target + ":WORKFLOW.md"} {
		if _, statErr := os.Stat(p); !os.IsNotExist(statErr) {
			t.Fatalf("unexpected file created at %q (stat err = %v)", p, statErr)
		}
	}
}

func runGit(t *testing.T, dir, gitBin string, args ...string) {
	t.Helper()
	cmd := exec.Command(gitBin, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
}

func runGitOutput(t *testing.T, dir, gitBin string, args ...string) string {
	t.Helper()
	cmd := exec.Command(gitBin, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
	return string(out)
}
