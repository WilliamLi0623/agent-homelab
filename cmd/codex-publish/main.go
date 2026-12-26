// Command codex-publish is the operator-only CLI for inspecting sealed
// custody results and explicitly publishing an approved attempt to GitHub.
// Workers never receive GitHub credentials or run this command.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/publication"
	"github.com/WilliamLi0623/agent-homelab/internal/safehttp"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

const (
	defaultDBPath       = "/var/lib/codex-controller/controller.sqlite"
	defaultGitBaseURL   = "https://github.com"
	defaultGitHubAPIURL = "https://api.github.com"
	maxDiffPreviewBytes = 16 << 10

	// maxPRTitleObjectiveBytes caps the objective text in a default PR title.
	maxPRTitleObjectiveBytes = 72
)

type custodyReader interface {
	Read(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64) (controllercustody.Receipt, error)
	ReadDiff(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64, int) (controllercustody.AttemptDiff, error)
}

type dependencies struct {
	openStore      func(string) (*store.Store, error)
	openCustody    func(string, string, uint32, ...controllercustody.Limits) (custodyReader, error)
	custodyRepoDir func(custodyRoot, specSHA string, revision int64) string
	remoteURL      func(baseURL, repository string) (string, error)
	httpClient     *http.Client
	getenv         func(string) string
	stdout         io.Writer
}

func defaultDependencies() dependencies {
	return dependencies{
		openStore: store.Open,
		openCustody: func(root, gitBinary string, ownerUID uint32, limits ...controllercustody.Limits) (custodyReader, error) {
			return controllercustody.New(root, gitBinary, ownerUID, limits...)
		},
		custodyRepoDir: defaultCustodyRepoDir,
		remoteURL:      githubRemoteURL,
		httpClient:     &http.Client{Timeout: 30 * time.Second},
		getenv:         os.Getenv,
		stdout:         os.Stdout,
	}
}

type config struct {
	dbPath          string
	executionConfig string
	custodyRoot     string
	gitBinary       string
	ownerUID        uint
	taskID          string
	attemptID       string
	confirm         bool
	reconcile       bool
	draft           bool
	tokenFile       string
	gitBaseURL      string
	githubAPIURL    string
	baseBranch      string
	title           string
	body            string
}

type executionFileConfig struct {
	CustodyRoot      string                   `json:"custody_root"`
	CustodyGitBinary string                   `json:"custody_git_binary"`
	CustodyLimits    controllercustody.Limits `json:"custody_limits"`
}

type outputSummary struct {
	Mode               string                   `json:"mode"`
	Confirmed          bool                     `json:"confirmed"`
	Draft              bool                     `json:"draft,omitempty"`
	TaskID             string                   `json:"task_id"`
	AttemptID          string                   `json:"attempt_id"`
	Repository         string                   `json:"repository"`
	BaseBranch         string                   `json:"base_branch"`
	Branch             string                   `json:"branch"`
	CommitSHA          string                   `json:"commit_sha"`
	CustodyReference   string                   `json:"custody_reference"`
	ValidationExitCode int                      `json:"validation_exit_code"`
	DiffStat           string                   `json:"diff_stat"`
	DiffTruncated      bool                     `json:"diff_truncated"`
	RemoteState        string                   `json:"remote_state,omitempty"`
	PullRequest        *publication.PullRequest `json:"pull_request,omitempty"`
}

func main() {
	if err := run(context.Background(), os.Args[1:], defaultDependencies()); err != nil {
		fmt.Fprintf(os.Stderr, "codex-publish: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, deps dependencies) error {
	cfg, err := parseFlags(args, deps.getenv)
	if err != nil {
		return err
	}
	if cfg.reconcile && !cfg.confirm {
		return errors.New("--reconcile requires --confirm")
	}

	var custodyLimits []controllercustody.Limits
	if cfg.executionConfig != "" {
		raw, err := os.ReadFile(cfg.executionConfig)
		if err != nil {
			return fmt.Errorf("read execution config: %w", err)
		}
		var execCfg executionFileConfig
		if err := json.Unmarshal(raw, &execCfg); err != nil {
			return fmt.Errorf("decode execution config: %w", err)
		}
		if cfg.custodyRoot == "" {
			cfg.custodyRoot = execCfg.CustodyRoot
		}
		if cfg.gitBinary == "" {
			cfg.gitBinary = execCfg.CustodyGitBinary
		}
		if execCfg.CustodyLimits != (controllercustody.Limits{}) {
			custodyLimits = append(custodyLimits, execCfg.CustodyLimits)
		}
	}
	if cfg.custodyRoot == "" {
		return errors.New("--custody-root (or --execution-config with custody_root) is required")
	}
	if cfg.gitBinary == "" {
		resolved, err := exec.LookPath("git")
		if err != nil {
			return fmt.Errorf("resolve git binary: %w", err)
		}
		cfg.gitBinary = resolved
	}

	st, err := deps.openStore(cfg.dbPath)
	if err != nil {
		return fmt.Errorf("open controller database: %w", err)
	}
	defer st.Close()

	task, err := st.GetTask(ctx, cfg.taskID)
	if err != nil {
		return fmt.Errorf("load task: %w", err)
	}
	if task.State != domain.TaskSucceeded {
		return fmt.Errorf("task %s is in state %s; only SUCCEEDED tasks can be published", task.ID, task.State)
	}

	attempt, err := resolveAttempt(ctx, st, task.ID, cfg.attemptID)
	if err != nil {
		return err
	}
	if attempt.State != domain.AttemptCompleted {
		return fmt.Errorf("attempt %s is in state %s; only COMPLETED attempts can be published", attempt.ID, attempt.State)
	}

	in, err := st.GetExecutionInput(ctx, task.ID, attempt.ID)
	if err != nil {
		return fmt.Errorf("load execution input: %w", err)
	}
	if in.Sealed == nil || in.Sealed.State != workerprotocol.Succeeded || in.Sealed.ValidationExitCode != 0 {
		return errors.New("execution input does not hold a passing sealed result")
	}

	gitRef, err := st.GetGitRef(ctx, task.ID, attempt.ID)
	if err != nil {
		return fmt.Errorf("load git ref: %w", err)
	}
	commitSHA := in.Sealed.Artifact.Result
	if gitRef.Branch != in.Spec.Branch || gitRef.CommitSHA != commitSHA {
		return errors.New("git ref record does not match sealed execution result")
	}

	custody, err := deps.openCustody(cfg.custodyRoot, cfg.gitBinary, uint32(cfg.ownerUID), custodyLimits...)
	if err != nil {
		return fmt.Errorf("open custody store: %w", err)
	}
	receipt, err := custody.Read(ctx, in.Spec, in.Binding, in.Sealed.Revision)
	if err != nil {
		return fmt.Errorf("verify custody receipt: %w", err)
	}
	if in.CustodyReference != "" && receipt.Reference != in.CustodyReference {
		return errors.New("custody reference mismatch")
	}
	if receipt.Sealed.Artifact.Result != commitSHA {
		return errors.New("custody receipt commit does not match sealed artifact")
	}

	diff, err := custody.ReadDiff(ctx, in.Spec, in.Binding, in.Sealed.Revision, maxDiffPreviewBytes)
	if err != nil {
		return fmt.Errorf("read custody diff: %w", err)
	}

	repoDir := deps.custodyRepoDir(cfg.custodyRoot, in.Binding.SpecSHA256, in.Sealed.Revision)
	if err := verifyCustodyCommit(ctx, cfg.gitBinary, repoDir, commitSHA); err != nil {
		return err
	}

	branch := strings.TrimPrefix(in.Spec.Branch, "refs/heads/")
	baseBranch := cfg.baseBranch
	if baseBranch == "" {
		baseBranch, err = defaultBaseBranch(in.Spec)
		if err != nil {
			return err
		}
	}
	title := cfg.title
	if strings.TrimSpace(title) == "" {
		title = defaultPRTitle(task)
	}
	body := cfg.body
	if strings.TrimSpace(body) == "" {
		body = defaultPRBody(task, attempt, in, diff)
	}

	summary := outputSummary{
		Mode:               "dry-run",
		Confirmed:          cfg.confirm,
		Draft:              cfg.draft,
		TaskID:             task.ID,
		AttemptID:          attempt.ID,
		Repository:         in.Spec.Repository,
		BaseBranch:         baseBranch,
		Branch:             branch,
		CommitSHA:          commitSHA,
		CustodyReference:   receipt.Reference,
		ValidationExitCode: in.Sealed.ValidationExitCode,
		DiffStat:           diff.Stat,
		DiffTruncated:      diff.Truncated,
	}

	if !cfg.confirm {
		return writeJSON(deps.stdout, summary)
	}

	token, err := loadGitHubToken(cfg.tokenFile, deps.getenv)
	if err != nil {
		return err
	}
	remoteURL, err := deps.remoteURL(cfg.gitBaseURL, in.Spec.Repository)
	if err != nil {
		return err
	}
	if err := validateAPIBaseURL(cfg.githubAPIURL); err != nil {
		return err
	}

	remote := &compositeRemote{
		git: &gitPushRemote{
			gitBinary: cfg.gitBinary,
			repoDir:   repoDir,
			remoteURL: remoteURL,
			token:     token,
		},
		github: &publication.GitHubClient{
			BaseURL: cfg.githubAPIURL,
			Token:   token,
			HTTP:    safehttp.NoRedirect(deps.httpClient),
			Draft:   cfg.draft,
		},
	}
	pub := publication.Publisher{Remote: remote}
	req := publication.Request{
		Repository: in.Spec.Repository,
		Branch:     branch,
		CommitSHA:  commitSHA,
		BaseBranch: baseBranch,
		Title:      title,
		Body:       body,
	}

	var res publication.Result
	if cfg.reconcile {
		summary.Mode = "reconcile"
		res, err = pub.Reconcile(ctx, req)
	} else {
		summary.Mode = "publish"
		res, err = pub.Publish(ctx, req)
	}
	if err != nil {
		return err
	}
	summary.RemoteState = string(res.State)
	if res.PR.Number != 0 || res.PR.URL != "" {
		pr := res.PR
		summary.PullRequest = &pr
	}
	if _, err := st.RecordGitPublication(ctx, task.ID, attempt.ID, in.Spec.Branch, commitSHA, summary.RemoteState, res.PR.URL); err != nil {
		return fmt.Errorf("record git publication: %w", err)
	}
	return writeJSON(deps.stdout, summary)
}

func parseFlags(args []string, getenv func(string) string) (config, error) {
	dbDefault := strings.TrimSpace(getenv("CODEX_CONTROLLER_DB"))
	if dbDefault == "" {
		dbDefault = defaultDBPath
	}
	cfg := config{
		dbPath:          dbDefault,
		executionConfig: strings.TrimSpace(getenv("CODEX_CONTROLLER_EXECUTION_CONFIG")),
		gitBaseURL:      defaultGitBaseURL,
		githubAPIURL:    defaultGitHubAPIURL,
	}
	fs := flag.NewFlagSet("codex-publish", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.dbPath, "db", cfg.dbPath, "Path to controller SQLite database")
	fs.StringVar(&cfg.executionConfig, "execution-config", cfg.executionConfig, "Path to controller execution JSON")
	fs.StringVar(&cfg.custodyRoot, "custody-root", "", "Path to controller custody root")
	fs.StringVar(&cfg.gitBinary, "git-binary", "", "Path to git binary")
	fs.UintVar(&cfg.ownerUID, "owner-uid", 0, "Expected owner UID of custody root")
	fs.StringVar(&cfg.taskID, "task", "", "Task ID to inspect or publish")
	fs.StringVar(&cfg.attemptID, "attempt", "", "Attempt ID (defaults to latest attempt)")
	fs.BoolVar(&cfg.confirm, "confirm", false, "Actually push branch and open/reuse PR (default false: dry-run)")
	fs.BoolVar(&cfg.reconcile, "reconcile", false, "Reconcile existing remote branch without pushing (requires --confirm)")
	fs.BoolVar(&cfg.draft, "draft", false, "Create pull request as a draft PR when opening a new PR")
	fs.StringVar(&cfg.tokenFile, "github-token-file", "", "Path to file containing GitHub token (<= 0640)")
	fs.StringVar(&cfg.gitBaseURL, "git-base-url", cfg.gitBaseURL, "Git remote base URL")
	fs.StringVar(&cfg.githubAPIURL, "github-api-url", cfg.githubAPIURL, "GitHub REST API base URL")
	fs.StringVar(&cfg.baseBranch, "base-branch", "", "Target PR base branch (defaults to the branch the task started from; required when base_ref is a commit ID)")
	fs.StringVar(&cfg.title, "title", "", "Pull request title")
	fs.StringVar(&cfg.body, "body", "", "Pull request body")

	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	if strings.TrimSpace(cfg.taskID) == "" {
		return config{}, errors.New("--task is required")
	}
	return cfg, nil
}

func resolveAttempt(ctx context.Context, st *store.Store, taskID, attemptID string) (domain.Attempt, error) {
	if attemptID != "" {
		attempt, err := st.GetAttempt(ctx, taskID, attemptID)
		if err != nil {
			return domain.Attempt{}, fmt.Errorf("load attempt: %w", err)
		}
		return attempt, nil
	}
	attempts, err := st.ListAttempts(ctx, taskID)
	if err != nil {
		return domain.Attempt{}, fmt.Errorf("list attempts: %w", err)
	}
	if len(attempts) == 0 {
		return domain.Attempt{}, fmt.Errorf("task %s has no attempts", taskID)
	}
	return attempts[len(attempts)-1], nil
}

func defaultCustodyRepoDir(custodyRoot, specSHA string, revision int64) string {
	h := sha256.Sum256([]byte("controller-custody-v1\x00" + specSHA + "\x00" + strconv.FormatInt(revision, 10)))
	return filepath.Join(custodyRoot, hex.EncodeToString(h[:]), "repo.git")
}

func verifyCustodyCommit(ctx context.Context, gitBinary, repoDir, commitSHA string) error {
	cmd := exec.CommandContext(ctx, gitBinary, "-C", repoDir, "rev-parse", "--verify", commitSHA+"^{commit}")
	cmd.Env = cleanGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("custody repo missing commit %s: %v (%s)", commitSHA, err, strings.TrimSpace(string(out)))
	}
	if strings.TrimSpace(string(out)) != commitSHA {
		return fmt.Errorf("custody repo resolved %q, want %q", strings.TrimSpace(string(out)), commitSHA)
	}
	return nil
}

func loadGitHubToken(tokenFile string, getenv func(string) string) (string, error) {
	if tokenFile != "" {
		info, err := os.Lstat(tokenFile)
		if err != nil {
			return "", fmt.Errorf("stat github token file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return "", errors.New("github token file must be a regular file")
		}
		if runtime.GOOS != "windows" && info.Mode().Perm()&0o137 != 0 {
			return "", fmt.Errorf("github token file permissions %04o are too permissive (require <= 0640)", info.Mode().Perm())
		}
		raw, err := os.ReadFile(tokenFile)
		if err != nil {
			return "", fmt.Errorf("read github token file: %w", err)
		}
		token := cleanToken(string(raw))
		if token == "" {
			return "", errors.New("github token file is empty")
		}
		return token, nil
	}
	token := cleanToken(getenv("GITHUB_TOKEN"))
	if token == "" {
		return "", errors.New("--github-token-file or GITHUB_TOKEN is required when --confirm is set")
	}
	return token, nil
}

func cleanToken(raw string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "\ufeff"))
}

func githubRemoteURL(baseURL, repository string) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("invalid --git-base-url %q: must use https with host", baseURL)
	}
	if parsed.User != nil {
		return "", errors.New("--git-base-url must not embed credentials")
	}
	return strings.TrimRight(baseURL, "/") + "/" + repository + ".git", nil
}

func validateAPIBaseURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("invalid --github-api-url %q", raw)
	}
	if parsed.Scheme == "https" {
		return nil
	}
	host := parsed.Hostname()
	if parsed.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return nil
	}
	return fmt.Errorf("invalid --github-api-url %q: non-loopback endpoint must use https", raw)
}

// defaultBaseBranch returns the branch the task started from. A task pinned to
// a commit ID names no branch, so the operator has to choose the PR base.
func defaultBaseBranch(spec workerprotocol.Spec) (string, error) {
	if strings.HasPrefix(spec.CanonicalRef, "refs/heads/") {
		return strings.TrimPrefix(spec.CanonicalRef, "refs/heads/"), nil
	}
	if isCommitID(spec.CanonicalRef) || isCommitID(spec.RequestedRef) {
		return "", fmt.Errorf("task base_ref %s is a commit ID, not a branch; pass --base-branch <branch> to name the pull request base", spec.RequestedRef)
	}
	return strings.TrimPrefix(spec.RequestedRef, "refs/heads/"), nil
}

// isCommitID uses the source resolver's rule for a full commit ID: 40 or 64
// hexadecimal characters in either case.
func isCommitID(ref string) bool {
	if len(ref) != 40 && len(ref) != 64 {
		return false
	}
	_, err := hex.DecodeString(ref)
	return err == nil
}

func defaultPRTitle(task domain.Task) string {
	line := strings.TrimSpace(task.Objective)
	if idx := strings.IndexAny(line, "\r\n"); idx >= 0 {
		line = strings.TrimSpace(line[:idx])
	}
	if len(line) > maxPRTitleObjectiveBytes {
		// Back up to a rune boundary so a multi-byte character is never split.
		cut := maxPRTitleObjectiveBytes
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = line[:cut]
	}
	if line == "" {
		return fmt.Sprintf("[codex] %s", task.ID)
	}
	return fmt.Sprintf("[codex] %s (%s)", line, task.ID)
}

func defaultPRBody(task domain.Task, attempt domain.Attempt, in store.ExecutionInput, diff controllercustody.AttemptDiff) string {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "Published from verified controller custody.\n\n")
	fmt.Fprintf(&buf, "- Task ID: `%s`\n", task.ID)
	fmt.Fprintf(&buf, "- Attempt ID: `%s`\n", attempt.ID)
	fmt.Fprintf(&buf, "- Base Ref: `%s` (`%s`)\n", in.Spec.CanonicalRef, in.Spec.BaseCommit)
	fmt.Fprintf(&buf, "- Commit SHA: `%s`\n", in.Sealed.Artifact.Result)
	fmt.Fprintf(&buf, "- Validation Exit Code: `%d`\n", in.Sealed.ValidationExitCode)
	if strings.TrimSpace(diff.Stat) != "" {
		fmt.Fprintf(&buf, "\n```\n%s\n```\n", strings.TrimSpace(diff.Stat))
	}
	return buf.String()
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func cleanGitEnv() []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
	if path := os.Getenv("PATH"); path != "" {
		env = append(env, "PATH="+path)
	}
	if systemRoot := os.Getenv("SystemRoot"); systemRoot != "" {
		env = append(env, "SystemRoot="+systemRoot)
	}
	return env
}

type compositeRemote struct {
	git    *gitPushRemote
	github *publication.GitHubClient
}

func (c *compositeRemote) Push(ctx context.Context, repository, branch, commitSHA string) error {
	return c.git.Push(ctx, repository, branch, commitSHA)
}

func (c *compositeRemote) FindOpenPullRequest(ctx context.Context, repository, headBranch, baseBranch string) (publication.PullRequest, bool, error) {
	return c.github.FindOpenPullRequest(ctx, repository, headBranch, baseBranch)
}

func (c *compositeRemote) CreatePullRequest(ctx context.Context, repository, branch, baseBranch, title, body string) (publication.PullRequest, error) {
	return c.github.CreatePullRequest(ctx, repository, branch, baseBranch, title, body)
}

type gitPushRemote struct {
	gitBinary string
	repoDir   string
	remoteURL string
	token     string
}

func (g *gitPushRemote) Push(ctx context.Context, _, branch, commitSHA string) error {
	if err := verifyCustodyCommit(ctx, g.gitBinary, g.repoDir, commitSHA); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, g.gitBinary, "-C", g.repoDir, "push", "--", g.remoteURL, commitSHA+":refs/heads/"+branch)
	env := cleanGitEnv()
	if g.token != "" && (strings.HasPrefix(g.remoteURL, "https://") || strings.HasPrefix(g.remoteURL, "http://")) {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
		env = append(env,
			"GIT_CONFIG_COUNT=2",
			"GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
			"GIT_CONFIG_KEY_1=http.followRedirects",
			"GIT_CONFIG_VALUE_1=false",
		)
	}
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if g.token != "" {
			basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.token))
			msg = strings.ReplaceAll(msg, g.token, "[REDACTED]")
			msg = strings.ReplaceAll(msg, basic, "[REDACTED]")
		}
		return fmt.Errorf("git push failed: %v (%s)", err, msg)
	}
	return nil
}
