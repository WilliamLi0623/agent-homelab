package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"github.com/WilliamLi0623/agent-homelab/internal/workspace"
)

type agentdFlags struct {
	codex, listen string
	selfTest      selfTestOptions
}

type selfTestOptions struct {
	policyFile, repository, commit string
	// policyOwner is the required owner UID of the policy file; the
	// command line always uses 0, as start-up does.
	policyOwner uint32
}

var errFlags = errors.New("invalid flags: the source self-test needs -self-test-source, -self-test-repository and -self-test-commit together, and no other flag")

// parseFlags keeps the existing flags unchanged and adds the source self-test,
// which runs alone: it never opens the control listener or starts Codex.
func parseFlags(args []string) (agentdFlags, bool, error) {
	var f agentdFlags
	set := flag.NewFlagSet(os.Args[0], flag.ContinueOnError)
	set.SetOutput(io.Discard)
	set.StringVar(&f.codex, "codex", "codex", "Codex executable")
	set.StringVar(&f.listen, "listen", "", "HTTP listen address")
	set.StringVar(&f.selfTest.policyFile, "self-test-source", "", "source self-test: repository policy file, decoded exactly as at start-up; runs the start-up tool preflight and one real pinned source checkout into a temporary attempt directory, prints one line (self-test: pass source_checkout <seconds> | self-test: fail <stage>/<class>) and exits 0 on pass")
	set.StringVar(&f.selfTest.repository, "self-test-repository", "", "source self-test: repository name as listed in the policy")
	set.StringVar(&f.selfTest.commit, "self-test-commit", "", "source self-test: full commit object ID to check out")
	if args == nil {
		args = []string{}
	}
	if err := set.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			set.SetOutput(os.Stderr)
			set.Usage()
			return f, false, flag.ErrHelp
		}
		return f, false, errFlags
	}
	if set.NArg() != 0 {
		return f, false, errFlags
	}
	seen := map[string]bool{}
	set.Visit(func(fl *flag.Flag) { seen[fl.Name] = true })
	selfTest := seen["self-test-source"] || seen["self-test-repository"] || seen["self-test-commit"]
	if !selfTest {
		return f, false, nil
	}
	if !seen["self-test-source"] || !seen["self-test-repository"] || !seen["self-test-commit"] || seen["codex"] || seen["listen"] {
		return f, false, errFlags
	}
	return f, true, nil
}

// sourceSelfTest proves, with this binary and this image's tools, that the
// production source acquisition works: the same policy decoder, the same
// tool preflight (minimum Git repositorysource.MinimumGitVersion and a real
// --attr-source probe), then repositorysource.New and workspace.PreparePinned
// with the policy's timeout and resource guards. It needs no Controller, no
// listener, no attempt identity and no credentials. Output is exactly one
// line; a failure reason is an enumerated setup detail, never text from Git,
// a path, a URL or policy contents.
func sourceSelfTest(ctx context.Context, stdout io.Writer, opts selfTestOptions) int {
	fail := func(detail string) int {
		if !wp.ValidSetupDetail(detail) {
			detail = wp.InternalSetupDetail
		}
		_, _ = fmt.Fprintf(stdout, "self-test: fail %s\n", detail)
		return 1
	}
	policy, e := readRepositoryPolicy(opts.policyFile, opts.policyOwner)
	if e != nil {
		return fail("source.policy/invalid")
	}
	if e = repositorysource.CheckTools(ctx, policy); e != nil {
		return fail(setupDetailFor(e))
	}
	started := time.Now()
	resolver, e := repositorysource.New(policy)
	if e != nil {
		return fail(setupDetailFor(sourceSetupFailure(e, "source.policy", "invalid")))
	}
	pin, e := resolver.CommitPin(opts.repository, opts.commit)
	if e != nil {
		return fail(setupDetailFor(sourceSetupFailure(e, "source.policy", "invalid")))
	}
	dir, e := os.MkdirTemp("", "agentd-self-test-")
	if e != nil {
		return fail("workspace/unavailable")
	}
	defer os.RemoveAll(dir)
	const attempt = "self-test"
	if e = workspace.PreparePinned(ctx, pin, filepath.Join(dir, attempt), attempt, resolver); e != nil {
		return fail(setupDetailFor(sourceSetupFailure(e, "workspace", "invalid")))
	}
	_, _ = fmt.Fprintf(stdout, "self-test: pass source_checkout %.3f\n", time.Since(started).Seconds())
	return 0
}
