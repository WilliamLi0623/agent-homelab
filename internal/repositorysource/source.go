// Package repositorysource resolves and checks out Git objects under an explicit
// repository allowlist. It never consults the calling process's credentials.
package repositorysource

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Pin names a verified commit and the configured repository it came from.
// Callers must durably approve the entire pin before authorizing a checkout.
type Pin struct {
	Repository         string
	RepositoryIdentity string
	CanonicalRef       string
	CommitSHA          string
	ObjectFormat       string
}

// SourcePolicy is trusted deployment configuration, never task input. The empty
// allowlist denies every repository. Executables must be trusted absolute paths.
// ScratchRoot is a dedicated 0700 directory owned by this service; its durable
// resource policy rejects incompatible limits across restarts or processes.
type SourcePolicy struct {
	GitBinary             string
	ResourceLimiterBinary string
	Limits                ResourceLimits
	ScratchRoot           string
	Repositories          map[string]Source
	Timeout               time.Duration
}

// Source binds a public repository identifier to one approved transport/location.
// HTTPS redirects are disabled. Local repositories require AllowFile explicitly.
type Source struct {
	Transport   string
	Location    string
	AllowFile   bool
	Credentials *CredentialAdapter
}

// CredentialAdapter provides a trusted, absolute askpass executable and fixed
// REPOSITORY_* environment values. No ambient provider, SSH, Git or HOME settings
// are inherited. The helper itself is deployment-owned code, outside task control.
type CredentialAdapter struct {
	AskPassPath string
	Env         map[string]string
}

type Resolver struct {
	policy           SourcePolicy
	rootIdentity     os.FileInfo
	scratchRoots     sync.Map
	uncertainScratch sync.Map
}

func New(policy SourcePolicy) (*Resolver, error) {
	resolver, err := newResolver(policy)
	if err != nil {
		return nil, staged("source.policy", "invalid", err)
	}
	return resolver, nil
}

func newResolver(policy SourcePolicy) (*Resolver, error) {
	if !supportsProcessGroups || !supportsResourceLimits {
		return nil, errors.New("isolated repository commands are unsupported on this platform")
	}
	if !trustedExecutable(policy.GitBinary) || !filepath.IsAbs(policy.ScratchRoot) || filepath.Clean(policy.ScratchRoot) != policy.ScratchRoot {
		return nil, errors.New("invalid repository source policy")
	}
	if err := noSymlinkPath(policy.ScratchRoot); err != nil {
		return nil, errors.New("invalid source scratch root")
	}
	info, err := os.Stat(policy.ScratchRoot)
	if err != nil || !info.IsDir() {
		return nil, errors.New("invalid source scratch root")
	}
	if policy.Timeout == 0 {
		policy.Timeout = 30 * time.Second
	}
	if policy.Timeout < 0 || policy.Timeout > 2*time.Minute {
		return nil, errors.New("invalid source timeout")
	}
	policy.Limits, err = normalizeResources(policy.Limits)
	if err != nil {
		return nil, err
	}
	if policy.ResourceLimiterBinary == "" {
		policy.ResourceLimiterBinary = "/usr/bin/prlimit"
	}
	if !trustedExecutable(policy.ResourceLimiterBinary) {
		return nil, errResource
	}
	copied := make(map[string]Source, len(policy.Repositories))
	for repository, source := range policy.Repositories {
		if repository == "" || repository != strings.TrimSpace(repository) {
			return nil, errors.New("invalid repository identity")
		}
		if err := validateSource(source); err != nil {
			return nil, err
		}
		if source.Credentials != nil {
			adapter := *source.Credentials
			adapter.Env = make(map[string]string, len(source.Credentials.Env))
			for key, value := range source.Credentials.Env {
				adapter.Env[key] = value
			}
			source.Credentials = &adapter
		}
		copied[repository] = source
	}
	policy.Repositories = copied
	resolver := &Resolver{policy: policy}
	if err := resolver.initResourceRoot(); err != nil {
		return nil, err
	}
	return resolver, nil
}

func validateSource(source Source) error {
	switch source.Transport {
	case "https":
		u, err := url.Parse(source.Location)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || strings.ContainsAny(source.Location, "\r\n\x00") {
			return errors.New("invalid HTTPS source")
		}
	case "file":
		if !source.AllowFile || !filepath.IsAbs(source.Location) || filepath.Clean(source.Location) != source.Location || source.Credentials != nil {
			return errors.New("local repository source is not explicitly allowed")
		}
		if err := noSymlinkPath(source.Location); err != nil {
			return errors.New("invalid local repository source")
		}
	default:
		return errors.New("repository transport is not allowed")
	}
	if adapter := source.Credentials; adapter != nil {
		if !trustedExecutable(adapter.AskPassPath) {
			return errors.New("invalid credential adapter")
		}
		for key, value := range adapter.Env {
			if !strings.HasPrefix(key, "REPOSITORY_") || strings.ContainsRune(value, 0) || len(key) > 128 {
				return errors.New("invalid credential adapter environment")
			}
			for _, c := range key {
				if c != '_' && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
					return errors.New("invalid credential adapter environment")
				}
			}
		}
	}
	return nil
}

func trustedExecutable(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0
}

func identity(source Source) string {
	sum := sha256.Sum256([]byte(source.Transport + "\x00" + source.Location))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func (r *Resolver) source(repository string) (Source, error) {
	if r == nil {
		return Source{}, errors.New("repository source is not configured")
	}
	source, ok := r.policy.Repositories[repository]
	if !ok {
		return Source{}, errors.New("repository is not allowed")
	}
	// Local paths are checked again, so a later symlink substitution fails closed.
	if err := validateSource(source); err != nil {
		return Source{}, err
	}
	return source, nil
}

// LocalMirrorInfo returns the trusted Git binary and local bare mirror path
// when the repository is backed by an explicit local `file` source.
func (r *Resolver) LocalMirrorInfo(repository string) (gitBinary, repoDir string, ok bool) {
	if r == nil {
		return "", "", false
	}
	src, err := r.source(repository)
	if err != nil || src.Transport != "file" || !src.AllowFile {
		return "", "", false
	}
	return r.policy.GitBinary, src.Location, true
}

// ValidatePin checks a durable pin against configured policy without Git or I/O.
func (r *Resolver) ValidatePin(pin Pin) error {
	if r == nil {
		return errors.New("repository source is not configured")
	}
	source, allowed := r.policy.Repositories[pin.Repository]
	if !allowed {
		return errors.New("repository is not allowed")
	}
	canonical, refErr := canonicalRef(pin.CanonicalRef)
	if !fullSHA(pin.CommitSHA) || pin.CommitSHA != strings.ToLower(pin.CommitSHA) || objectFormat(pin.CommitSHA) != pin.ObjectFormat || pin.RepositoryIdentity != identity(source) || refErr != nil || canonical != pin.CanonicalRef || (fullSHA(canonical) && canonical != pin.CommitSHA) {
		return errors.New("invalid or mismatched source pin")
	}
	return nil
}

// CommitPin builds the durable pin for a full commit object ID of an allowed
// repository, as approving that exact commit would. It performs no I/O.
func (r *Resolver) CommitPin(repository, commit string) (Pin, error) {
	if r == nil {
		return Pin{}, staged("source.policy", "invalid", errors.New("repository source is not configured"))
	}
	source, allowed := r.policy.Repositories[repository]
	if !allowed {
		return Pin{}, staged("source.policy", "denied", errors.New("repository is not allowed"))
	}
	if !fullSHA(commit) || commit != strings.ToLower(commit) {
		return Pin{}, staged("source.policy", "invalid", errors.New("invalid source commit"))
	}
	pin := Pin{Repository: repository, RepositoryIdentity: identity(source), CanonicalRef: commit, CommitSHA: commit, ObjectFormat: objectFormat(commit)}
	if err := r.ValidatePin(pin); err != nil {
		return Pin{}, staged("source.policy", "invalid", err)
	}
	return pin, nil
}

func canonicalRef(ref string) (string, error) {
	if fullSHA(ref) {
		return strings.ToLower(ref), nil
	}
	if ref == "HEAD" {
		return ref, nil
	}
	if !strings.HasPrefix(ref, "refs/") {
		ref = "refs/heads/" + ref
	}
	if !strings.HasPrefix(ref, "refs/heads/") {
		return "", errors.New("unsupported repository ref")
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || part[0] == '.' || part[0] == '-' || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") || strings.Contains(part, "..") {
			return "", errors.New("invalid repository ref")
		}
		for _, c := range part {
			if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
				return "", errors.New("invalid repository ref")
			}
		}
	}
	return ref, nil
}

func fullSHA(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func objectFormat(sha string) string {
	if len(sha) == 64 {
		return "sha256"
	}
	return "sha1"
}

func (r *Resolver) Resolve(ctx context.Context, repository, requestedRef string) (Pin, error) {
	source, err := r.source(repository)
	if err != nil {
		return Pin{}, err
	}
	ref, err := canonicalRef(requestedRef)
	if err != nil {
		return Pin{}, err
	}
	if ctx == nil {
		return Pin{}, errors.New("invalid source context")
	}
	ctx, cancel := context.WithTimeout(ctx, r.policy.Timeout)
	defer cancel()
	scratch, err := r.scratch(ctx)
	if err != nil {
		return Pin{}, err
	}
	defer r.releaseScratch(scratch)
	sha := ref
	if !fullSHA(ref) {
		output, err := r.run(ctx, scratch, source, scratch, "ls-remote", "--symref", "--", source.Location, ref)
		if err != nil {
			return Pin{}, err
		}
		sha, ref, err = advertisedRef(output, ref)
		if err != nil {
			return Pin{}, err
		}
	}
	pin := Pin{Repository: repository, RepositoryIdentity: identity(source), CanonicalRef: ref, CommitSHA: sha, ObjectFormat: objectFormat(sha)}
	repo, err := r.fetch(ctx, scratch, source, pin)
	if err != nil {
		return Pin{}, err
	}
	if _, err := r.verifyCheckoutBudget(ctx, scratch, source, repo, pin); err != nil {
		return Pin{}, err
	}
	return pin, nil
}

func advertisedRef(output, requested string) (string, string, error) {
	sha, canonical := "", requested
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 2 || fields[1] != requested {
			return "", "", errors.New("invalid source advertisement")
		}
		if strings.HasPrefix(fields[0], "ref: ") {
			if requested != "HEAD" || canonical != "HEAD" {
				return "", "", errors.New("ambiguous source advertisement")
			}
			var err error
			canonical, err = canonicalRef(strings.TrimPrefix(fields[0], "ref: "))
			if err != nil || !strings.HasPrefix(canonical, "refs/heads/") {
				return "", "", errors.New("invalid HEAD target")
			}
		} else {
			if !fullSHA(fields[0]) || sha != "" {
				return "", "", errors.New("invalid source commit")
			}
			sha = strings.ToLower(fields[0])
		}
	}
	if sha == "" {
		return "", "", errors.New("repository ref is unavailable")
	}
	return sha, canonical, nil
}

func (r *Resolver) scratch(ctx context.Context) (string, error) {
	return r.reserveScratch(ctx)
}

// fetch asks for the advertised object ID, never the moving ref. It verifies a
// real commit object after transfer. A server that no longer serves it fails closed.
func (r *Resolver) fetch(ctx context.Context, scratch string, source Source, pin Pin) (string, error) {
	repo := filepath.Join(scratch, "objects.git")
	if _, err := r.run(ctx, scratch, source, scratch, "init", "--bare", "--template=", "--object-format="+pin.ObjectFormat, repo); err != nil {
		return "", staged("source.fetch", "", err)
	}
	if _, err := r.run(ctx, scratch, source, repo, "fetch", "--no-tags", "--no-write-fetch-head", "--", source.Location, pin.CommitSHA); err != nil {
		return "", staged("source.fetch", "", err)
	}
	if err := r.verifyResourcePack(ctx, scratch, source, repo, pin); err != nil {
		return "", staged("source.verify", "", err)
	}
	kind, err := r.run(ctx, scratch, source, repo, "cat-file", "-t", pin.CommitSHA)
	if err != nil || strings.TrimSpace(kind) != "commit" {
		return "", staged("source.resolve", "not_found", resolveCause(err, "source pin does not identify a commit"))
	}
	actual, err := r.run(ctx, scratch, source, repo, "rev-parse", "--verify", pin.CommitSHA+"^{commit}")
	if err != nil || strings.TrimSpace(actual) != pin.CommitSHA {
		return "", staged("source.resolve", "not_found", resolveCause(err, "source commit verification failed"))
	}
	return repo, nil
}

// Checkout fetches and verifies the approved pin in private scratch, then creates
// a new destination and checks out detached HEAD. Existing paths are never reused.
//
// Every error is classified for DescribeFailure; its message stays generic.
func (r *Resolver) Checkout(ctx context.Context, pin Pin, destination string) error {
	if err := r.ValidatePin(pin); err != nil {
		return staged("source.policy", "denied", err)
	}
	source, err := r.source(pin.Repository)
	if err != nil {
		return staged("source.policy", "denied", err)
	}
	if ctx == nil || !filepath.IsAbs(destination) || filepath.Clean(destination) != destination {
		return staged("workspace", "invalid", errors.New("invalid checkout destination"))
	}
	if err := noSymlinkPath(filepath.Dir(destination)); err != nil {
		return staged("workspace", "invalid", errors.New("unsafe checkout destination"))
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		return staged("workspace", "invalid", errors.New("checkout destination already exists or cannot be inspected"))
	}
	ctx, cancel := context.WithTimeout(ctx, r.policy.Timeout)
	defer cancel()
	scratch, err := r.scratch(ctx)
	if err != nil {
		return staged("source.scratch", "", err)
	}
	defer r.releaseScratch(scratch)
	repo, err := r.fetch(ctx, scratch, source, pin)
	if err != nil {
		return err
	}
	attributes, err := r.verifyCheckoutBudget(ctx, scratch, source, repo, pin)
	if err != nil {
		return staged("source.budget", "", err)
	}
	// Reserve only after verification; mkdir is exclusive even if another caller races.
	if err := os.Mkdir(destination, 0700); err != nil {
		return staged("workspace", "invalid", errors.New("checkout destination cannot be created"))
	}
	local := Source{Transport: "file", Location: repo, AllowFile: true}
	if _, err := r.run(ctx, scratch, local, scratch, "clone", "--template=", "--no-checkout", "--no-hardlinks", "--", repo, destination); err != nil {
		return staged("source.checkout", "", err)
	}
	checkout := []string{"checkout", "--detach", pin.CommitSHA, "--"}
	if attributes {
		checkout = append([]string{"--attr-source=" + pin.CommitSHA}, checkout...)
	}
	if _, err := r.run(ctx, scratch, local, destination, checkout...); err != nil {
		return staged("source.checkout", "", err)
	}
	actual, err := r.run(ctx, scratch, local, destination, "rev-parse", "--verify", "HEAD")
	if err != nil || strings.TrimSpace(actual) != pin.CommitSHA {
		return staged("source.checkout", "invalid", resolveCause(err, "checkout HEAD does not match approved source pin"))
	}
	return nil
}

// resolveCause keeps a command's classification (for example a timeout) but
// always reports the fixed message of the failed check.
func resolveCause(err error, message string) error {
	var f *sourceFailure
	if errors.As(err, &f) && f.class != "" && f.class != "git_exit" {
		return classified(f.class, f.code, errors.New(message))
	}
	return errors.New(message)
}

func noSymlinkPath(path string) error {
	for {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return errors.New("symlink path")
		}
		parent := filepath.Dir(path)
		if path == parent {
			return nil
		}
		path = parent
	}
}

const outputLimit = 64 * 1024

type boundedOutput struct {
	mu       sync.Mutex
	buffer   bytes.Buffer
	exceeded bool
	cancel   context.CancelFunc
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	length := len(p)
	if b.buffer.Len()+length > outputLimit {
		b.exceeded = true
		b.cancel()
		return length, nil
	}
	_, _ = b.buffer.Write(p)
	return length, nil
}

func (r *Resolver) run(ctx context.Context, scratch string, source Source, dir string, args ...string) (string, error) {
	return r.runTo(ctx, scratch, source, dir, nil, args...)
}

func (r *Resolver) runTo(ctx context.Context, scratch string, source Source, dir string, sink io.Writer, args ...string) (string, error) {
	return r.runToLimit(ctx, scratch, source, dir, sink, 64<<20, nil, args...)
}

func (r *Resolver) runToLimit(ctx context.Context, scratch string, source Source, dir string, sink io.Writer, streamLimit int64, stdin io.Reader, args ...string) (string, error) {
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	options := []string{"-c", "protocol.allow=never", "-c", "protocol." + source.Transport + ".allow=always", "-c", "credential.helper=", "-c", "core.hooksPath=" + filepath.Join(scratch, "no-hooks"), "-c", "http.followRedirects=false", "-c", "core.askPass=", "-c", "submodule.recurse=false", "-c", "fetch.unpackLimit=1", "-c", "transfer.unpackLimit=1", "-c", "gc.auto=0", "-c", "maintenance.auto=false", "-c", "fetch.writeCommitGraph=false", "-c", "pack.writeReverseIndex=false", "-c", "pack.threads=1", "-c", "pack.windowMemory=16m", "-c", "core.deltaBaseCacheLimit=16m", "-c", "core.packedGitLimit=64m", "-c", "fetch.fsckObjects=true"}
	commandArgs := append(resourceArguments(r.policy.Limits), r.policy.GitBinary)
	commandArgs = append(commandArgs, append(options, args...)...)
	cmd := exec.CommandContext(ctx, r.policy.ResourceLimiterBinary, commandArgs...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C", "HOME=" + filepath.Join(scratch, "home"), "XDG_CONFIG_HOME=" + filepath.Join(scratch, "home"), "TMPDIR=" + scratch, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull, "GIT_CEILING_DIRECTORIES=" + filepath.Dir(dir), "GIT_TERMINAL_PROMPT=0", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1"}
	if adapter := source.Credentials; adapter != nil {
		cmd.Env = append(cmd.Env, "GIT_ASKPASS="+adapter.AskPassPath)
		keys := make([]string, 0, len(adapter.Env))
		for key := range adapter.Env {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			cmd.Env = append(cmd.Env, key+"="+adapter.Env[key])
		}
	}
	output := &boundedOutput{cancel: cancel}
	diagnostic := &boundedOutput{cancel: cancel}
	cmd.Stdout = output
	if sink != nil {
		cmd.Stdout = &resourceSink{writer: sink, cancel: cancel, limit: streamLimit}
	}
	cmd.Stderr = diagnostic
	cmd.Stdin = stdin
	configureProcess(cmd)
	cmd.WaitDelay = 500 * time.Millisecond
	err := cmd.Run()
	cleanupProcess(cmd)
	if cmd.Process != nil && !confirmResourceCleanup(cmd.Process.Pid) {
		r.uncertainScratch.Store(scratch, struct{}{})
		_ = os.WriteFile(filepath.Join(scratch, "process-cleanup-unknown"), []byte("unsettled process group\n"), 0600)
		return "", classified("cleanup_unknown", 0, errResource)
	}
	if output.exceeded || diagnostic.exceeded {
		return "", classified("output_limit", 0, errors.New("repository command output exceeded limit"))
	}
	if err != nil {
		var exit *exec.ExitError
		exitCode := -1
		if errors.As(err, &exit) {
			exitCode = exit.ExitCode()
		} else if cmd.Process == nil {
			// The limiter itself could not be started.
			return "", classified("tool_unsupported:prlimit", 0, errors.New("repository command failed"))
		}
		// Only a fixed token is matched; diagnostics are never returned.
		diagnostic.mu.Lock()
		unknownOption := bytes.Contains(diagnostic.buffer.Bytes(), []byte("unknown option")) || bytes.Contains(diagnostic.buffer.Bytes(), []byte("unknown switch"))
		diagnostic.mu.Unlock()
		if ctx.Err() != nil {
			// A local cancellation (stream or output budget) is a resource refusal.
			return "", commandFailure(parent, fmt.Errorf("repository command cancelled: %w", ctx.Err()), -1, false)
		}
		// Command error and diagnostics can contain source URLs or credentials.
		return "", commandFailure(parent, errors.New("repository command failed"), exitCode, unknownOption)
	}
	return output.buffer.String(), nil
}
