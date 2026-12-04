package workspace

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/git"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
)

type commandRunner struct{}

// Runner executes a command with separated arguments in dir.
type Runner = git.Runner

// PreparePinned prepares the exact source approved by the Controller.
func PreparePinned(ctx context.Context, pin repositorysource.Pin, workspace, attemptID string, resolver *repositorysource.Resolver) error {
	if ctx == nil || resolver == nil || !safeAttemptID(attemptID) || !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || filepath.Base(workspace) != attemptID {
		return errors.New("invalid pinned workspace request")
	}
	// Parents must already belong to the attempt manager. Refuse symlinks,
	// including dangling links, rather than following a substituted workspace.
	for path := filepath.Dir(workspace); ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe pinned workspace parent")
		}
		if path == filepath.Dir(path) {
			break
		}
	}
	return resolver.Checkout(ctx, pin, workspace)
}

func (commandRunner) Run(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), err
	}
	return string(out), nil
}

// Prepare creates an attempt-scoped local checkout at workspace.
// It never runs remote or push operations and refuses to reuse any path.
func Prepare(ctx context.Context, repository, baseRef, workspace, attemptID string, runner Runner) error {
	if ctx == nil {
		return errors.New("invalid workspace request")
	}
	if strings.TrimSpace(repository) == "" || strings.TrimSpace(baseRef) == "" || !safeAttemptID(attemptID) {
		return errors.New("invalid workspace request")
	}
	// checkout receives baseRef before its "--" separator: refuse anything Git
	// could parse as an option, and whitespace or control characters.
	if strings.HasPrefix(baseRef, "-") || strings.IndexFunc(baseRef, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return errors.New("invalid workspace request")
	}
	if workspace == "" || !filepath.IsAbs(workspace) || filepath.Base(workspace) != attemptID {
		return errors.New("invalid workspace request")
	}

	info, err := os.Stat(workspace)
	if err == nil {
		if info.IsDir() {
			return errors.New("workspace already exists")
		}
		return errors.New("workspace path already exists")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return errors.New("workspace cannot be inspected")
	}
	if err := os.MkdirAll(workspace, 0700); err != nil {
		return errors.New("workspace cannot be created")
	}
	if runner == nil {
		runner = commandRunner{}
	}

	cloneArgs := []string{"clone", "--no-checkout"}
	// clone --branch accepts a short branch/tag name, not refs/heads/main.
	// HEAD and exact object IDs are resolved by the checkout after cloning.
	if baseRef != "HEAD" && !isFullObjectID(baseRef) {
		cloneArgs = append(cloneArgs, "--branch", strings.TrimPrefix(baseRef, "refs/heads/"))
	}
	cloneArgs = append(cloneArgs, "--", cloneSource(repository), workspace)
	if _, err := runner.Run(ctx, filepath.Dir(workspace), "git", cloneArgs...); err != nil {
		return errors.New("workspace clone failed")
	}
	if _, err := runner.Run(ctx, workspace, "git", "-C", workspace, "checkout", "--detach", baseRef, "--"); err != nil {
		return errors.New("workspace checkout failed")
	}
	return nil
}

func cloneSource(repository string) string {
	repository = strings.TrimSpace(repository)
	parts := strings.Split(repository, "/")
	if len(parts) == 2 && validRepositoryPart(parts[0]) && validRepositoryPart(parts[1]) {
		return "https://github.com/" + parts[0] + "/" + parts[1] + ".git"
	}
	return repository
}

func validRepositoryPart(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' && char != '_' && char != '.' {
			return false
		}
	}
	return true
}

func isFullObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}

func safeAttemptID(value string) bool {
	if value == "" || len(value) > 64 || value == "." || value == ".." {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' && char != '_' && char != '.' {
			return false
		}
	}
	return true
}
