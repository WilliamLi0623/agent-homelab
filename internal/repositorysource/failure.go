package repositorysource

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// MinimumGitVersion is the oldest Git with the global --attr-source option
// that attribute-pinned checkout budgets and checkouts rely on.
const MinimumGitVersion = "2.41"

const minimumGitMajor, minimumGitMinor = 2, 41

// Failure is a bounded, enumerated description of a source failure. Stage and
// Class come from fixed strings in this package, never from Git output,
// paths, URLs or credentials. ExitCode is set only for Class "git_exit".
type Failure struct {
	Stage    string
	Class    string
	ExitCode int
}

type sourceFailure struct {
	stage, class string
	code         int
	err          error
}

func (e *sourceFailure) Error() string { return e.err.Error() }
func (e *sourceFailure) Unwrap() error { return e.err }

// DescribeFailure returns the outermost staged classification of err.
func DescribeFailure(err error) (Failure, bool) {
	var f *sourceFailure
	if !errors.As(err, &f) || f.stage == "" || f.class == "" {
		return Failure{}, false
	}
	return Failure{Stage: f.stage, Class: f.class, ExitCode: f.code}, true
}

func classified(class string, code int, err error) error {
	return &sourceFailure{class: class, code: code, err: err}
}

// staged attaches stage to err unless an inner step already did. A class
// found on an inner command wins over fallback; a bare errResource is a
// resource refusal; anything else uses fallback, or "internal".
func staged(stage, fallback string, err error) error {
	if err == nil {
		return nil
	}
	var f *sourceFailure
	if errors.As(err, &f) {
		if f.stage != "" {
			return err
		}
		return &sourceFailure{stage: stage, class: f.class, code: f.code, err: err}
	}
	class := fallback
	if errors.Is(err, errResource) {
		class = "resource_limit"
	}
	if class == "" {
		class = "internal"
	}
	return &sourceFailure{stage: stage, class: class, err: err}
}

// resourceCause keeps errResource as the refusal while retaining the class of
// the command that caused it (for example an unsupported Git option).
func resourceCause(err error) error {
	var f *sourceFailure
	if errors.As(err, &f) && f.class != "" {
		return &sourceFailure{class: f.class, code: f.code, err: errResource}
	}
	return errResource
}

func commandFailure(parent context.Context, err error, exitCode int, unknownOption bool) error {
	switch {
	case errors.Is(parent.Err(), context.DeadlineExceeded):
		return classified("timeout", 0, err)
	case parent.Err() != nil:
		return classified("cancelled", 0, err)
	case exitCode == 129 || unknownOption:
		// Usage errors on this package's fixed argv mean the configured Git
		// does not support it, as with --attr-source before Git 2.41.
		return classified("tool_unsupported:git", 0, err)
	case exitCode >= 1 && exitCode <= 255:
		return classified("git_exit", exitCode, err)
	default:
		return classified("resource_limit", 0, err)
	}
}

// gitVersionSupported parses the first line of "git version" output.
func gitVersionSupported(output string) bool {
	line, _, _ := strings.Cut(output, "\n")
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "git version ")
	if !ok {
		return false
	}
	version, _, _ := strings.Cut(rest, " ")
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || major < 0 || minor < 0 {
		return false
	}
	return major > minimumGitMajor || major == minimumGitMajor && minor >= minimumGitMinor
}

// CheckTools proves, before any task, that the configured limiter and Git
// can run the commands checkout depends on: a supported version and a real
// --attr-source conversion in a private temporary repository. It needs no
// network and no source repository. Failures are stage "tools".
func CheckTools(ctx context.Context, policy SourcePolicy) error {
	fail := func(class string) error {
		return &sourceFailure{stage: "tools", class: class, err: errors.New("repository tools unsupported")}
	}
	if ctx == nil {
		return fail("internal")
	}
	if policy.ResourceLimiterBinary == "" {
		policy.ResourceLimiterBinary = "/usr/bin/prlimit"
	}
	if !trustedExecutable(policy.ResourceLimiterBinary) {
		return fail("tool_unsupported:prlimit")
	}
	if !trustedExecutable(policy.GitBinary) {
		return fail("tool_unsupported:git")
	}
	limits, err := normalizeResources(policy.Limits)
	if err != nil {
		return fail("invalid")
	}
	policy.Limits = limits
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "repository-tool-check-")
	if err != nil {
		return fail("unavailable")
	}
	defer os.RemoveAll(dir)
	probe := &Resolver{policy: policy}
	local := Source{Transport: "file"}
	run := func(cwd string, args ...string) (string, error) {
		out, err := probe.run(ctx, dir, local, cwd, args...)
		if err != nil {
			var f *sourceFailure
			if errors.As(err, &f) && (f.class == "tool_unsupported:prlimit" || f.class == "timeout" || f.class == "cancelled") {
				return "", fail(f.class)
			}
			return "", fail("tool_unsupported:git")
		}
		return out, nil
	}
	out, err := run(dir, "version")
	if err != nil {
		return err
	}
	if !gitVersionSupported(out) {
		return fail("tool_unsupported:git")
	}
	work := filepath.Join(dir, "probe")
	if _, err := run(dir, "init", "--quiet", "--template=", work); err != nil {
		return err
	}
	if os.WriteFile(filepath.Join(work, ".gitattributes"), []byte("probe.txt text eol=crlf\n"), 0600) != nil || os.WriteFile(filepath.Join(work, "probe.txt"), []byte("x\n"), 0600) != nil {
		return fail("unavailable")
	}
	if _, err := run(work, "add", "--", ".gitattributes", "probe.txt"); err != nil {
		return err
	}
	tree, err := run(work, "write-tree")
	if err != nil {
		return err
	}
	tree = strings.TrimSpace(tree)
	// Leave the attributes only in the tree, as in the bare checkout scratch.
	if _, err := run(work, "rm", "--cached", "--quiet", "--", ".gitattributes"); err != nil {
		return err
	}
	if os.Remove(filepath.Join(work, ".gitattributes")) != nil {
		return fail("unavailable")
	}
	blob, err := run(work, "rev-parse", "--verify", tree+":probe.txt")
	if err != nil {
		return err
	}
	blob = strings.TrimSpace(blob)
	plain, err := run(work, "cat-file", "--filters", "--path=probe.txt", blob)
	if err != nil {
		return err
	}
	pinned, err := run(work, "--attr-source="+tree, "cat-file", "--filters", "--path=probe.txt", blob)
	if err != nil {
		return err
	}
	if plain != "x\n" || pinned != "x\r\n" {
		return fail("tool_unsupported:git")
	}
	return nil
}
