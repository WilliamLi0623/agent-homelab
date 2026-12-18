package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/agentd"
	"github.com/WilliamLi0623/agent-homelab/internal/git"
	"github.com/WilliamLi0623/agent-homelab/internal/muse"
	"github.com/WilliamLi0623/agent-homelab/internal/worker"
	"github.com/WilliamLi0623/agent-homelab/internal/workspace"
)

type request struct {
	Prompt string `json:"prompt"`
}
type response struct {
	ThreadID  string   `json:"thread_id"`
	Events    []string `json:"events"`
	CommitSHA string   `json:"commit_sha,omitempty"`
}

const maxRequestLine = 1 << 20

type runner interface {
	StartNewTurn(context.Context, string) (string, []agentd.Event, error)
	ResumeThread(context.Context, string) error
	StartTurn(context.Context, string, string) (string, error)
	CollectTurnEvents(context.Context) ([]agentd.Event, error)
}

type session struct {
	runner        runner
	mu            sync.Mutex
	thread        string
	result        *response
	commitSHAFile string
	environment   map[string]string
	commitRunner  git.Runner
}

func newSession(runner runner) *session {
	return newSessionWithEnvironment(runner, os.Environ(), nil)
}

func newSessionWithEnvironment(runner runner, environment []string, commitRunner git.Runner) *session {
	values := make(map[string]string)
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			values[name] = value
		}
	}
	return &session{runner: runner, commitSHAFile: values["CODEX_COMMIT_SHA_FILE"], environment: values, commitRunner: commitRunner}
}

func (s *session) run(ctx context.Context, input request) (response, error) {
	if !s.mu.TryLock() {
		return response{}, errors.New("agentd request already in progress")
	}
	defer s.mu.Unlock()
	if s.thread == "" {
		thread, events, err := s.runner.StartNewTurn(ctx, input.Prompt)
		if err != nil {
			return response{}, err
		}
		s.thread = thread
		result, err := s.resultFor(ctx, thread, events)
		if err != nil {
			return response{}, err
		}
		s.result = &result
		return result, nil
	}
	if err := s.runner.ResumeThread(ctx, s.thread); err != nil {
		return response{}, err
	}
	if _, err := s.runner.StartTurn(ctx, s.thread, input.Prompt); err != nil {
		return response{}, err
	}
	events, err := s.runner.CollectTurnEvents(ctx)
	if err != nil {
		return response{}, err
	}
	result, err := s.resultFor(ctx, s.thread, events)
	if err != nil {
		return response{}, err
	}
	s.result = &result
	return result, nil
}

func (s *session) resultFor(ctx context.Context, thread string, events []agentd.Event) (response, error) {
	if isToolLoopValues(s.environment) && !containsEvent(events, "muse.tool_call") {
		return response{}, errors.New("tool-loop completed without terminal tool call")
	}
	commitSHA, err := worker.CommitConfiguredWorkspace(ctx, s.environment, s.commitRunner)
	if err != nil {
		return response{}, err
	}
	if commitSHA == "" {
		commitSHA = readCommitSHA(s.commitSHAFile)
	}
	return response{ThreadID: thread, Events: summarizeEvents(events), CommitSHA: commitSHA}, nil
}

func containsEvent(events []agentd.Event, method string) bool {
	for _, event := range events {
		if event.Method == method {
			return true
		}
	}
	return false
}

func (s *session) lastResult() (response, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.result == nil {
		return response{}, false
	}
	return *s.result, true
}

type clientRunner struct{ client *agentd.Client }

func (r clientRunner) StartNewTurn(ctx context.Context, prompt string) (string, []agentd.Event, error) {
	return r.client.StartNewTurn(ctx, prompt)
}
func (r clientRunner) ResumeThread(ctx context.Context, thread string) error {
	return r.client.ResumeThread(ctx, thread)
}
func (r clientRunner) StartTurn(ctx context.Context, thread, prompt string) (string, error) {
	return r.client.StartTurn(ctx, thread, prompt)
}
func (r clientRunner) CollectTurnEvents(ctx context.Context) ([]agentd.Event, error) {
	return r.client.CollectTurnEvents(ctx)
}

type museRunner struct {
	runner  *muse.Runner
	thread  string
	pending []agentd.Event
}

func (r *museRunner) StartNewTurn(ctx context.Context, prompt string) (string, []agentd.Event, error) {
	result, err := r.runner.Run(ctx, prompt)
	if err != nil {
		return "", nil, err
	}
	r.thread = result.ResponseID
	return r.thread, toAgentdEvents(result.Events), nil
}

func (r *museRunner) ResumeThread(_ context.Context, thread string) error {
	if r.thread == "" || thread != r.thread {
		return fmt.Errorf("Muse response thread %q is unavailable", thread)
	}
	return nil
}

func (r *museRunner) StartTurn(ctx context.Context, _ string, prompt string) (string, error) {
	result, err := r.runner.Run(ctx, prompt)
	if err != nil {
		return "", err
	}
	r.thread = result.ResponseID
	r.pending = toAgentdEvents(result.Events)
	return result.ResponseID, nil
}

func (r *museRunner) CollectTurnEvents(_ context.Context) ([]agentd.Event, error) {
	events := r.pending
	r.pending = nil
	return events, nil
}

func toAgentdEvents(events []muse.Event) []agentd.Event {
	converted := make([]agentd.Event, 0, len(events))
	for _, event := range events {
		converted = append(converted, agentd.Event{Method: event.Method, Params: event.Params})
	}
	return converted
}

func newConfiguredRunner(environment []string) (runner, error) {
	values := environmentValues(environment)
	model := strings.TrimSpace(values["CODEX_MODEL"])
	profile := strings.TrimSpace(values["CODEX_MODEL_PROFILE"])
	loopModel := model
	if loopModel != "muse-spark-1.3-contributor" && loopModel != "muse-ember-1.1" && loopModel != "glm-5.3-flash" {
		loopModel = profile
	}
	if loopModel != "muse-spark-1.3-contributor" && loopModel != "muse-ember-1.1" && loopModel != "glm-5.3-flash" {
		return nil, errors.New("tool-loop runner is not configured for this model profile")
	}
	workspace := strings.TrimSpace(values["CODEX_WORKSPACE"])
	if workspace == "" {
		return nil, errors.New("tool-loop runner requires CODEX_WORKSPACE")
	}
	if strings.TrimSpace(values["CODEX_OPENAI_BASE_URL"]) == "" || strings.TrimSpace(values["CODEX_API_KEY"]) == "" {
		return nil, errors.New("tool-loop runner requires CODEX_OPENAI_BASE_URL and CODEX_API_KEY")
	}
	baseURL := values["CODEX_OPENAI_BASE_URL"]
	reasoningEffort, err := configuredReasoningEffort(loopModel, values["CODEX_MODEL_REASONING_EFFORT"])
	if err != nil {
		return nil, err
	}
	var client muse.ResponsesClient
	manualContinuation := false
	switch values["CODEX_WIRE_API"] {
	case "responses":
		if loopModel != "muse-spark-1.3-contributor" && loopModel != "muse-ember-1.1" {
			return nil, errors.New("GLM requires CODEX_WIRE_API=chat-completions")
		}
		client = muse.NewHTTPClient(baseURL, values["CODEX_API_KEY"], nil)
		manualContinuation = isCCHResponsesEndpoint(baseURL, values["CODEX_CCH_HOSTS"])
	case "chat-completions":
		client = muse.NewChatHTTPClient(baseURL, values["CODEX_API_KEY"], nil)
		manualContinuation = true
	default:
		return nil, errors.New("tool-loop runner requires CODEX_WIRE_API=responses or chat-completions")
	}
	museLoop := muse.NewRunner(client, muse.NewTerminal(workspace), loopModel)
	museLoop.ReasoningEffort = reasoningEffort
	museLoop.ManualContinuation = manualContinuation
	return &museRunner{runner: museLoop}, nil
}

func configuredReasoningEffort(model, configured string) (string, error) {
	want := map[string]string{
		"glm-5.3-flash":              "max",
		"muse-spark-1.3-contributor": "xhigh",
		"muse-ember-1.1":             "xhigh",
	}[model]
	if want == "" {
		return strings.TrimSpace(configured), nil
	}
	configured = strings.TrimSpace(configured)
	if configured == "" {
		return want, nil
	}
	if configured != want {
		return "", fmt.Errorf("model %q requires reasoning effort %q", model, want)
	}
	return configured, nil
}

// isCCHResponsesEndpoint reports whether baseURL points at a CC Hub gateway.
// Real hostnames are deployment configuration, not source: cchHosts is a
// comma-separated CODEX_CCH_HOSTS list. The documentation placeholder host is
// always accepted so tests and examples need no configuration.
func isCCHResponsesEndpoint(baseURL, cchHosts string) bool {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := parsed.Hostname()
	if strings.EqualFold(host, "cc-hub.example.invalid") {
		return true
	}
	for _, configured := range strings.Split(cchHosts, ",") {
		if configured = strings.TrimSpace(configured); configured != "" && strings.EqualFold(host, configured) {
			return true
		}
	}
	return false
}

func main() {
	if os.Getenv("HOMELAB_LEGACY_EXECUTABLE_UNFREEZE") != "owner-break-glass-retained-line" {
		fmt.Fprintln(os.Stderr, "agentd is retired and frozen; refusing to run. See docs/migration/frozen-audit-disposition-2026-10-14.md.")
		os.Exit(1)
	}

	opts, selfTest, flagErr := parseFlags(os.Args[1:])
	if errors.Is(flagErr, flag.ErrHelp) {
		os.Exit(0)
	}
	if flagErr != nil {
		fmt.Fprintln(os.Stderr, "agentd:", flagErr)
		os.Exit(2)
	}
	codex, listen := &opts.codex, &opts.listen
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if selfTest {
		os.Exit(sourceSelfTest(ctx, os.Stdout, opts.selfTest))
	}
	environment := os.Environ()
	if strings.TrimSpace(*listen) != "" {
		if err := serveControl(ctx, *listen, *codex, environment); err != nil {
			fatal(errControl)
		}
		return
	}
	if err := validateEnvironment(environment); err != nil {
		fatal(err)
	}
	if strings.TrimSpace(os.Getenv("CODEX_CLI_VERSION")) == "" {
		versionCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		if version, err := installedCodexVersion(versionCtx, *codex); err == nil {
			_ = os.Setenv("CODEX_CLI_VERSION", version)
		}
		cancel()
	}
	if err := prepareConfiguredWorkspace(ctx, environment, nil); err != nil {
		fatal(err)
	}
	var configuredRunner runner
	var process *agentd.Process
	var err error
	if isToolLoopEnvironment(environment) {
		configuredRunner, err = newConfiguredRunner(environment)
		if err != nil {
			fatal(err)
		}
	} else {
		if err := ensureCodexConfig(environment); err != nil {
			fatal(err)
		}
		process, err = agentd.StartCodexAppServer(ctx, *codex, environment)
		if err != nil {
			fatal(err)
		}
		defer func() { _ = process.Close() }()
		configuredRunner = clientRunner{client: process.Client}
	}
	session := newSession(configuredRunner)
	output := bufio.NewWriter(os.Stdout)
	encoder := json.NewEncoder(output)
	reader := bufio.NewReader(os.Stdin)
	for {
		input, err := decodeNextRequest(reader)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			fatal(err)
		}
		result, err := session.run(ctx, input)
		if err != nil {
			fatal(err)
		}
		if err := encoder.Encode(result); err != nil {
			fatal(err)
		}
		if err := output.Flush(); err != nil {
			fatal(err)
		}
	}
}

func installedCodexVersion(ctx context.Context, executable string) (string, error) {
	output, err := exec.CommandContext(ctx, executable, "--version").Output()
	if err != nil {
		return "", errors.New("could not identify installed Codex CLI version")
	}
	return parseCodexVersion(string(output))
}

func parseCodexVersion(output string) (string, error) {
	for _, field := range strings.Fields(output) {
		field = strings.TrimPrefix(field, "codex-cli")
		field = strings.TrimPrefix(field, "codex")
		field = strings.Trim(field, "v ")
		parts := strings.Split(field, ".")
		if len(parts) != 3 {
			continue
		}
		valid := true
		for _, part := range parts {
			for _, char := range part {
				if char < '0' || char > '9' {
					valid = false
					break
				}
			}
		}
		if valid {
			return field, nil
		}
	}
	return "", errors.New("Codex CLI version output was not recognized")
}

func waitForHTTPServer(ctx context.Context) {
	<-ctx.Done()
}

// Retained callers cannot construct an unauthenticated production listener.
func newHTTPHandler(_ *session) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeHTTPError(w, http.StatusUnauthorized, "unauthorized")
	})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	data, err := json.Marshal(value)
	if err == nil {
		_, _ = w.Write(data)
	}
}

func writeHTTPError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func decodeNextRequest(reader *bufio.Reader) (request, error) {
	line, err := readRequestLine(reader)
	if err != nil {
		return request{}, err
	}
	decoder := json.NewDecoder(strings.NewReader(string(line)))
	decoder.DisallowUnknownFields()
	var input request
	if err := decoder.Decode(&input); err != nil {
		return request{}, fmt.Errorf("decode worker request: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return request{}, errors.New("worker request line must contain one JSON object")
	}
	if strings.TrimSpace(input.Prompt) == "" {
		return request{}, errors.New("worker prompt is required")
	}
	return input, nil
}

func decodeEnvironmentRequest(raw string) (request, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var input request
	if err := decoder.Decode(&input); err != nil {
		return request{}, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return request{}, errors.New("environment request must contain one JSON object")
	}
	if strings.TrimSpace(input.Prompt) == "" {
		return request{}, errors.New("worker prompt is required")
	}
	return input, nil
}

// decodeRequest is retained for the package's legacy single-request tests.
// The worker entrypoint uses decodeNextRequest directly for its JSONL loop.
func decodeRequest(reader io.Reader) (request, error) {
	buffered := bufio.NewReader(reader)
	input, err := decodeNextRequest(buffered)
	if err != nil {
		return request{}, err
	}
	for {
		line, err := readRequestLine(buffered)
		if errors.Is(err, io.EOF) {
			return input, nil
		}
		if err != nil {
			return request{}, err
		}
		if len(bytes.TrimSpace(line)) != 0 {
			return request{}, errors.New("worker request must contain one JSON object")
		}
	}
}

func readRequestLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, err := reader.ReadSlice('\n')
		line = append(line, chunk...)
		if len(line) > maxRequestLine {
			return nil, errors.New("worker request exceeds 1 MiB")
		}
		if err == nil {
			return bytes.TrimSuffix(line, []byte{'\n'}), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			if len(line) == 0 {
				return nil, io.EOF
			}
			return line, nil
		}
		return nil, fmt.Errorf("read worker request: %w", err)
	}
}

func validateEnvironment(environment []string) error {
	values := make(map[string]string)
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			values[name] = value
		}
	}
	home := values["CODEX_HOME"]
	attemptID := values["CODEX_ATTEMPT_ID"]
	if strings.TrimSpace(home) == "" {
		return errors.New("agentd requires non-empty CODEX_HOME")
	}
	if !safeAttemptID(attemptID) {
		return errors.New("agentd requires non-empty safe CODEX_ATTEMPT_ID")
	}
	if !path.IsAbs(home) {
		return errors.New("agentd requires absolute CODEX_HOME")
	}
	if path.Base(path.Clean(home)) != attemptID {
		return errors.New("agentd requires CODEX_HOME basename to equal CODEX_ATTEMPT_ID")
	}
	return nil
}

func prepareConfiguredWorkspace(ctx context.Context, environment []string, runner workspace.Runner) error {
	values := make(map[string]string)
	for _, entry := range environment {
		name, value, ok := strings.Cut(entry, "=")
		if ok {
			values[name] = value
		}
	}
	repository := strings.TrimSpace(values["CODEX_REPOSITORY"])
	baseRef := strings.TrimSpace(values["CODEX_BASE_REF"])
	workspacePath := strings.TrimSpace(values["CODEX_WORKSPACE"])
	configured := 0
	for _, value := range []string{repository, baseRef, workspacePath} {
		if value != "" {
			configured++
		}
	}
	if configured == 0 {
		return nil
	}
	if configured != 3 {
		return errors.New("agentd workspace configuration is incomplete")
	}
	if err := workspace.Prepare(ctx, repository, baseRef, workspacePath, values["CODEX_ATTEMPT_ID"], runner); err != nil {
		return fmt.Errorf("agentd workspace preparation failed: %w", err)
	}
	return nil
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
func summarizeEvents(events []agentd.Event) []string {
	methods := make([]string, 0, len(events))
	for _, event := range events {
		if event.Method != "" {
			methods = append(methods, event.Method)
		}
	}
	return methods
}

func readCommitSHA(filename string) string {
	if !filepath.IsAbs(filename) {
		return ""
	}
	contents, err := os.ReadFile(filename)
	if err != nil || len(contents) != 40 {
		return ""
	}
	if _, err := hex.DecodeString(string(contents)); err != nil {
		return ""
	}
	return string(contents)
}

func fatal(err error) { _, _ = fmt.Fprintln(os.Stderr, err); os.Exit(1) }
