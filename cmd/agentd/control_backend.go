package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/agentd"
	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
	"github.com/WilliamLi0623/agent-homelab/internal/muse"
	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/workerartifact"
	"github.com/WilliamLi0623/agent-homelab/internal/workercontrol"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"github.com/WilliamLi0623/agent-homelab/internal/workspace"
)

var errValidation = errors.New("worker validation failed")
var errExecutionFailed = errors.New("worker model terminal failure")
var errOutcomeUnknown = errors.New("worker model outcome unknown")

func loadControlConfig(codex string, environment []string) (controlConfig, error) {
	values := environmentValues(environment)
	id := workercontrol.Identity{TaskID: values["CODEX_TASK_ID"], AttemptID: values["CODEX_ATTEMPT_ID"], SpecSHA256: values["CODEX_SPEC_SHA256"], KeyID: values["CODEX_AUTH_KEY_ID"]}
	if _, e := workercontrol.NewGuard(id, values["CODEX_WORKER_VERIFIER"]); e != nil || !wp.ValidID(values["CODEX_POD_UID"]) || validateEnvironment(environment) != nil {
		return controlConfig{}, errControl
	}
	work := values["CODEX_WORKSPACE"]
	if !filepath.IsAbs(work) || filepath.Clean(work) != work || filepath.Base(work) != id.AttemptID {
		return controlConfig{}, errControl
	}
	policy, e := readRepositoryPolicy(values["CODEX_REPOSITORY_POLICY_FILE"], 0)
	if e != nil {
		return controlConfig{}, errControl
	}
	cfg := controlConfig{identity: id, verifier: values["CODEX_WORKER_VERIFIER"], podUID: values["CODEX_POD_UID"], root: values["CODEX_CONTROL_ROOT"], workspace: work, gitBinary: policy.GitBinary}
	cfg.factory = productionFactory(codex, environment, policy)
	cfg.toolCheck = productionToolCheck(codex, environment, policy)
	cfg.quiesce = quiesceWorkerDomain
	return cfg, nil
}

// readRepositoryPolicy is the one reader and strict decoder of the worker
// repository policy, shared by start-up and the source self-test. Production
// passes owner UID 0: the mounted policy must be a root-owned 0600 file.
func readRepositoryPolicy(path string, owner uint32) (repositorysource.SourcePolicy, error) {
	var policy repositorysource.SourcePolicy
	raw, e := workerartifact.ReadOwnedFile(path, owner, wp.MaxControlBody)
	if e != nil {
		return policy, errControl
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&policy) != nil {
		return repositorysource.SourcePolicy{}, errControl
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return repositorysource.SourcePolicy{}, errControl
	}
	if !filepath.IsAbs(policy.GitBinary) || filepath.Clean(policy.GitBinary) != policy.GitBinary || !filepath.IsAbs(policy.ScratchRoot) || len(policy.Repositories) == 0 {
		return repositorysource.SourcePolicy{}, errControl
	}
	return policy, nil
}

func productionFactory(codex string, environment []string, policy repositorysource.SourcePolicy) backendFactory {
	values := environmentValues(environment)
	work := values["CODEX_WORKSPACE"]
	return func(ctx context.Context, req wp.TurnRequest) (controlBackend, error) {
		resolver, e := repositorysource.New(policy)
		if e != nil {
			return nil, sourceSetupFailure(e, "source.policy", "invalid")
		}
		pin := repositorysource.Pin{Repository: req.Spec.Repository, RepositoryIdentity: req.Spec.RepositoryIdentity, CanonicalRef: req.Spec.CanonicalRef, CommitSHA: req.Spec.BaseCommit, ObjectFormat: req.Spec.ObjectFormat}
		if e := workspace.PreparePinned(ctx, pin, work, req.Binding.AttemptID, resolver); e != nil {
			return nil, sourceSetupFailure(e, "workspace", "invalid")
		}
		var configured runner
		var process *agentd.Process
		var runnerErr error
		if isToolLoopEnvironment(environment) {
			configured, runnerErr = newConfiguredRunner(environment)
		} else {
			if ensureCodexConfig(environment) != nil {
				return nil, setupFailed("home", "invalid")
			}
			modelEnv := nativeModelEnvironment(values)
			if loginCodex(ctx, codex, modelEnv, values["CODEX_API_KEY"]) != nil {
				return nil, setupFailed("codex.login", "unavailable")
			}
			process, runnerErr = agentd.StartIsolatedCodexAppServer(ctx, codex, modelEnv)
			if runnerErr != nil {
				return nil, setupFailed("codex.app_server", "unavailable")
			}
			configured = &boundClientRunner{client: process.Client}
		}
		if runnerErr != nil {
			return nil, setupFailed("route", "invalid")
		}
		return &productionBackend{runner: configured, process: process, toolLoop: isToolLoopEnvironment(environment), commit: func(ctx context.Context) (string, error) {
			return commitControlled(ctx, work, policy.GitBinary, req.Spec, values)
		}}, nil
	}
}

// setupError carries one enumerated setup detail (workerprotocol vocabulary).
// Its message is the fixed errControl text.
type setupError struct{ detail string }

func (e *setupError) Error() string { return errControl.Error() }
func (e *setupError) Unwrap() error { return errControl }

func setupFailed(stage, class string) error {
	return &setupError{detail: wp.SetupDetail(stage, class, 0)}
}

// sourceSetupFailure keeps repositorysource's own stage and class when it
// classified the error, and otherwise uses the caller's fixed fallback.
func sourceSetupFailure(e error, stage, class string) error {
	if f, ok := repositorysource.DescribeFailure(e); ok {
		return &setupError{detail: wp.SetupDetail(f.Stage, f.Class, f.ExitCode)}
	}
	return setupFailed(stage, class)
}

// setupDetailFor never returns free text: an unclassified or invalid cause
// becomes the fixed internal detail.
func setupDetailFor(e error) string {
	var s *setupError
	if errors.As(e, &s) && wp.ValidSetupDetail(s.detail) {
		return s.detail
	}
	if f, ok := repositorysource.DescribeFailure(e); ok {
		return wp.SetupDetail(f.Stage, f.Class, f.ExitCode)
	}
	return wp.InternalSetupDetail
}

// productionToolCheck proves the external tools the configured route's setup
// path requires: the limiter and a Git that supports --attr-source, and the
// Codex executable for the native route (the tool loop does not run it).
func productionToolCheck(codex string, environment []string, policy repositorysource.SourcePolicy) func(context.Context) error {
	return func(ctx context.Context) error {
		if e := repositorysource.CheckTools(ctx, policy); e != nil {
			return e
		}
		if !isToolLoopEnvironment(environment) {
			if _, e := exec.LookPath(codex); e != nil {
				return setupFailed("tools", "tool_unsupported:codex")
			}
		}
		return nil
	}
}

func nativeModelEnvironment(values map[string]string) []string {
	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + values["CODEX_HOME"], "LANG=C", "LC_ALL=C"}
	for _, name := range []string{"CODEX_HOME", "CODEX_WORKSPACE", "CODEX_ATTEMPT_ID", "CODEX_MODEL", "CODEX_MODEL_PROFILE", "CODEX_MODEL_REASONING_EFFORT", "CODEX_OPENAI_BASE_URL", "CODEX_WIRE_API", "CODEX_CLI_VERSION"} {
		if value := values[name]; value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}
func loginCodex(parent context.Context, executable string, environment []string, key string) error {
	if key == "" || strings.ContainsAny(key, "\x00\r\n") {
		return errControl
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "login", "--with-api-key")
	cmd.Env = append([]string(nil), environment...)
	cmd.Stdin = strings.NewReader(key + "\n")
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	configureControlProcess(cmd)
	if cmd.Run() != nil {
		return errControl
	}
	return nil
}

type productionBackend struct {
	runner   runner
	process  *agentd.Process
	thread   string
	toolLoop bool
	commit   func(context.Context) (string, error)
}

func (b *productionBackend) Close() error {
	if b.process != nil {
		return b.process.Close()
	}
	return nil
}

// boundClientRunner retains the native turn ID returned by turn/start. A late
// terminal event for another thread or an older turn cannot settle this turn.
type boundClientRunner struct {
	client *agentd.Client
	turn   string
}

func (r *boundClientRunner) expectedTurnID() string { return r.turn }
func (r *boundClientRunner) StartNewTurn(ctx context.Context, prompt string) (string, []agentd.Event, error) {
	if e := r.client.Initialize(ctx); e != nil {
		return "", nil, e
	}
	thread, e := r.client.StartThread(ctx)
	if e != nil {
		return "", nil, e
	}
	if !representableThreadID(thread) {
		return "", nil, errOutcomeUnknown
	}
	if _, e = r.StartTurn(ctx, thread, prompt); e != nil {
		return thread, nil, e
	}
	events, e := r.client.CollectTurnEvents(ctx)
	return thread, events, e
}
func (r *boundClientRunner) ResumeThread(ctx context.Context, thread string) error {
	return r.client.ResumeThread(ctx, thread)
}
func (r *boundClientRunner) StartTurn(ctx context.Context, thread, prompt string) (string, error) {
	r.turn = ""
	turn, e := r.client.StartTurn(ctx, thread, prompt)
	if e == nil {
		r.turn = turn
	}
	return turn, e
}
func (r *boundClientRunner) CollectTurnEvents(ctx context.Context) ([]agentd.Event, error) {
	return r.client.CollectTurnEvents(ctx)
}

func (b *productionBackend) Run(ctx context.Context, prompt string) (string, string, error) {
	var events []agentd.Event
	var e error
	if b.thread == "" {
		b.thread, events, e = b.runner.StartNewTurn(ctx, prompt)
	} else {
		if e = b.runner.ResumeThread(ctx, b.thread); e == nil {
			var id string
			id, e = b.runner.StartTurn(ctx, b.thread, prompt)
			if e == nil && b.toolLoop {
				b.thread = id
			}
		}
		if e == nil {
			events, e = b.runner.CollectTurnEvents(ctx)
		}
	}
	if e != nil || !representableThreadID(b.thread) {
		return "", "", errOutcomeUnknown
	}
	turnID := ""
	if identity, ok := b.runner.(interface{ expectedTurnID() string }); ok {
		turnID = identity.expectedTurnID()
	}
	if e = terminalOutcome(events, b.toolLoop, b.thread, turnID); e != nil {
		return "", "", e
	}
	commit, e := b.commit(ctx)
	if e != nil {
		return "", "", e
	}
	return b.thread, commit, nil
}
func representableThreadID(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsAny(id, "\x00\r\n")
}

func terminalOutcome(events []agentd.Event, toolLoop bool, thread, turnID string) error {
	if len(events) == 0 {
		return errOutcomeUnknown
	}
	last := events[len(events)-1]
	if toolLoop {
		var end struct {
			ID string `json:"id"`
		}
		if last.Method != "muse.completed" || !containsEvent(events, "muse.tool_call") || decodeNativeEvidence(last.Params, &end, "id") != nil || end.ID != thread || thread == "" {
			return errOutcomeUnknown
		}
		return nil
	}
	terminals := 0
	for _, event := range events {
		if event.Method == "turn/completed" {
			last = event
			terminals++
		}
	}
	if terminals != 1 || turnID == "" {
		return errOutcomeUnknown
	}
	var end struct {
		ThreadID string `json:"threadId"`
		Turn     struct {
			ID     string          `json:"id"`
			Status string          `json:"status"`
			Error  json.RawMessage `json:"error"`
		} `json:"turn"`
	}
	var fields map[string]json.RawMessage
	if decodeNativeEvidence(last.Params, &fields, "threadId", "turn") != nil || decodeNativeEvidence(last.Params, &end, "threadId", "turn") != nil || decodeNativeEvidence(fields["turn"], &end.Turn, "id", "status", "error") != nil || end.ThreadID != thread || end.Turn.ID != turnID {
		return errOutcomeUnknown
	}
	switch end.Turn.Status {
	case "failed", "cancelled", "interrupted":
		return errExecutionFailed
	case "completed":
		if len(end.Turn.Error) == 0 || string(end.Turn.Error) == "null" {
			return nil
		}
	}
	return errOutcomeUnknown
}

// Native replies may carry extension fields, but evidence keys must be exact
// and unique before encoding/json can collapse or case-fold them.
func decodeNativeEvidence(raw []byte, out any, names ...string) error {
	if jsonstrict.Check(raw) != nil {
		return errOutcomeUnknown
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return errOutcomeUnknown
	}
	for key := range fields {
		for _, name := range names {
			if strings.EqualFold(key, name) && key != name {
				return errOutcomeUnknown
			}
		}
	}
	if json.Unmarshal(raw, out) != nil {
		return errOutcomeUnknown
	}
	return nil
}

// Validation and commit diagnostics stay in the child and are discarded. The
// receipt carries only a fixed code, a successful exit marker, and the exact OID.
func commitControlled(ctx context.Context, work, gitBinary string, spec wp.Spec, values map[string]string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	scratchRoot, err := os.MkdirTemp("", "agentd-validation-*")
	if err != nil {
		return "", errControl
	}
	defer os.RemoveAll(scratchRoot)
	for _, sub := range []string{"home", "cache/go-build", "pkg/mod", "go", "tmp"} {
		if err := os.MkdirAll(filepath.Join(scratchRoot, sub), 0o700); err != nil {
			return "", errControl
		}
	}
	homeDir := filepath.Join(scratchRoot, "home")
	cacheDir := filepath.Join(scratchRoot, "cache")
	goCache := filepath.Join(cacheDir, "go-build")
	goModCache := filepath.Join(scratchRoot, "pkg", "mod")
	goPath := filepath.Join(scratchRoot, "go")
	tmpDir := filepath.Join(scratchRoot, "tmp")
	pubCache := muse.PreparePubCache(filepath.Join(cacheDir, "pub-cache"))
	validationPath := muse.BuildWorkerPath(os.Getenv("CODEX_TOOLCHAIN_PATHS"))

	env := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + homeDir, "LANG=C", "LC_ALL=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1"}
	if name, email := values["CODEX_RESULT_AUTHOR_NAME"], values["CODEX_RESULT_AUTHOR_EMAIL"]; name != "" && email != "" && !strings.ContainsAny(name+email, "\x00\r\n") {
		env = append(env, "GIT_AUTHOR_NAME="+name, "GIT_COMMITTER_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_EMAIL="+email)
	}
	runGit := func(capture bool, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, gitBinary, append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)...)
		cmd.Dir = work
		cmd.Env = env
		configureControlProcess(cmd)
		if !capture {
			return "", cmd.Run()
		}
		var output boundedControlOutput
		cmd.Stdout = &output
		e := cmd.Run()
		if e != nil || output.full {
			return "", errControl
		}
		return strings.TrimSpace(output.String()), nil
	}
	top, e := runGit(true, "rev-parse", "--show-toplevel")
	if e != nil || top != work {
		return "", errControl
	}
	valBin := resolveExecutableInPath(spec.ValidationCommand[0], validationPath)
	validation := exec.CommandContext(ctx, valBin, spec.ValidationCommand[1:]...)
	validation.Dir = work
	validation.Env = []string{
		"PATH=" + validationPath,
		"HOME=" + homeDir,
		"XDG_CACHE_HOME=" + cacheDir,
		"GOCACHE=" + goCache,
		"GOMODCACHE=" + goModCache,
		"GOPATH=" + goPath,
		"GOTMPDIR=" + tmpDir,
		"TMPDIR=" + tmpDir,
		"PUB_CACHE=" + pubCache,
		"LANG=C",
		"LC_ALL=C",
	}
	if flutterRoot := muse.ResolveFlutterRoot(); flutterRoot != "" {
		validation.Env = append(validation.Env, "FLUTTER_ROOT="+flutterRoot)
	}
	configureControlProcess(validation)
	if validation.Run() != nil {
		return "", errValidation
	}
	if _, e = runGit(false, "add", "--all"); e != nil {
		return "", errControl
	}
	_, e = runGit(false, "diff", "--cached", "--quiet", "--exit-code")
	if e != nil {
		var exit *exec.ExitError
		if !errors.As(e, &exit) || exit.ExitCode() != 1 {
			return "", errControl
		}
		if _, e = runGit(false, "commit", "-m", "worker: complete authorized turn"); e != nil {
			return "", errControl
		}
	}
	oid, e := runGit(true, "rev-parse", "--verify", "HEAD^{commit}")
	if e != nil || !wp.ValidObjectID(oid, spec.ObjectFormat) {
		return "", errControl
	}
	if _, e = runGit(false, "merge-base", "--is-ancestor", spec.BaseCommit, oid); e != nil {
		return "", errControl
	}
	return oid, nil
}

func resolveExecutableInPath(name, pathValue string) string {
	if name == "" || strings.Contains(name, "/") {
		return name
	}
	for _, dir := range strings.Split(pathValue, ":") {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return name
}

type boundedControlOutput struct {
	bytes.Buffer
	full bool
}

func (b *boundedControlOutput) Write(p []byte) (int, error) {
	if len(p) > 4096-b.Len() {
		b.full = true
		return 0, errControl
	}
	return b.Buffer.Write(p)
}
