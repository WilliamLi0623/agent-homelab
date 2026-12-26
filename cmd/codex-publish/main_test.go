package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/publication"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type fakeCustody struct {
	receipt controllercustody.Receipt
	diff    controllercustody.AttemptDiff
}

func (f *fakeCustody) Read(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64) (controllercustody.Receipt, error) {
	return f.receipt, nil
}

func (f *fakeCustody) ReadDiff(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64, int) (controllercustody.AttemptDiff, error) {
	return f.diff, nil
}

func TestCodexPublishDryRunConfirmAndReconcile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()

	bareRemote := filepath.Join(tmp, "remote.git")
	custodyBare := filepath.Join(tmp, "custody-bare.git")
	work := filepath.Join(tmp, "work")
	runGit(t, tmp, "init", "--bare", bareRemote)
	runGit(t, tmp, "init", "--initial-branch=main", work)
	runGit(t, work, "config", "user.name", "Test User")
	runGit(t, work, "config", "user.email", "test@example.invalid")

	if err := os.WriteFile(filepath.Join(work, "BASE.txt"), []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", "BASE.txt")
	runGit(t, work, "commit", "-m", "base")
	baseCommit := strings.TrimSpace(runGit(t, work, "rev-parse", "HEAD"))

	if err := os.WriteFile(filepath.Join(work, "CHANGE.txt"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, work, "add", "CHANGE.txt")
	runGit(t, work, "commit", "-m", "change")
	resultCommit := strings.TrimSpace(runGit(t, work, "rev-parse", "HEAD"))
	runGit(t, work, "clone", "--bare", work, custodyBare)

	dbPath := filepath.Join(tmp, "controller.sqlite")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	task := domain.NewTask("task-pub-1", "octocat/demo", "main", "Publish clean change", "idem-pub-1")
	attempt, binding, sealed, custodyRef := setupCompletedPublishFixture(t, st, task, baseCommit, resultCommit)
	st.Close()

	tokenFile := filepath.Join(tmp, "gh-token")
	if err := os.WriteFile(tokenFile, []byte("ghs_test_secret_token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var prCreated bool
	var capturedAuth string
	var capturedPayload map[string]any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/octocat/demo/pulls":
			w.Header().Set("Content-Type", "application/json")
			if prCreated {
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"number":   42,
					"html_url": "https://example.invalid/octocat/demo/pull/42",
					"head":     map[string]any{"ref": workerprotocol.ExpectedBranch(task.ID, attempt.ID)[len("refs/heads/"):]},
					"base":     map[string]any{"ref": "main"},
				}})
				return
			}
			_, _ = w.Write([]byte("[]"))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/octocat/demo/pulls":
			prCreated = true
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capturedPayload)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number":   42,
				"html_url": "https://example.invalid/octocat/demo/pull/42",
				"head":     map[string]any{"ref": capturedPayload["head"]},
				"base":     map[string]any{"ref": capturedPayload["base"]},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	fc := &fakeCustody{
		receipt: controllercustody.Receipt{
			Version:    1,
			Reference:  custodyRef,
			SpecSHA256: binding.SpecSHA256,
			Revision:   1,
			Sealed:     sealed,
		},
		diff: controllercustody.AttemptDiff{
			Branch:     workerprotocol.ExpectedBranch(task.ID, attempt.ID),
			BaseCommit: baseCommit,
			CommitSHA:  resultCommit,
			Stat:       "CHANGE.txt | 1 +\n1 file changed, 1 insertion(+)",
			Truncated:  false,
		},
	}

	makeDeps := func(out *bytes.Buffer, remote string) dependencies {
		return dependencies{
			openStore: store.Open,
			openCustody: func(string, string, uint32, ...controllercustody.Limits) (custodyReader, error) {
				return fc, nil
			},
			custodyRepoDir: func(string, string, int64) string { return custodyBare },
			remoteURL:      func(string, string) (string, error) { return remote, nil },
			httpClient:     api.Client(),
			getenv:         func(string) string { return "" },
			stdout:         out,
		}
	}

	expectedBranch := "codex/" + task.ID + "/" + attempt.ID

	// 1. Dry-run leaves remote untouched and outputs verified JSON.
	var dryOut bytes.Buffer
	err = run(ctx, []string{
		"--db", dbPath,
		"--custody-root", tmp,
		"--task", task.ID,
	}, makeDeps(&dryOut, bareRemote))
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	var drySummary outputSummary
	if err := json.Unmarshal(dryOut.Bytes(), &drySummary); err != nil {
		t.Fatalf("decode dry-run json: %v (%s)", err, dryOut.String())
	}
	if drySummary.Mode != "dry-run" || drySummary.Confirmed || drySummary.CommitSHA != resultCommit || drySummary.Branch != expectedBranch || drySummary.CustodyReference != custodyRef {
		t.Fatalf("unexpected dry-run summary: %+v", drySummary)
	}
	if check := exec.Command("git", "-C", bareRemote, "rev-parse", "--verify", "refs/heads/"+drySummary.Branch).Run(); check == nil {
		t.Fatalf("dry-run unexpectedly pushed branch to bareRemote")
	}

	// 2. Confirm + --draft pushes commit from bare custody repo and creates a Draft PR via API.
	var pubOut bytes.Buffer
	err = run(ctx, []string{
		"--db", dbPath,
		"--custody-root", tmp,
		"--task", task.ID,
		"--confirm",
		"--draft",
		"--github-token-file", tokenFile,
		"--github-api-url", api.URL,
	}, makeDeps(&pubOut, bareRemote))
	if err != nil {
		t.Fatalf("publish failed: %v", err)
	}
	if capturedAuth != "Bearer ghs_test_secret_token" {
		t.Fatalf("unexpected auth header: %q", capturedAuth)
	}
	if capturedPayload["head"] != expectedBranch || capturedPayload["base"] != "main" || capturedPayload["draft"] != true {
		t.Fatalf("unexpected PR payload: %+v", capturedPayload)
	}
	gotSHA := strings.TrimSpace(runGit(t, bareRemote, "rev-parse", "refs/heads/"+expectedBranch))
	if gotSHA != resultCommit {
		t.Fatalf("remote branch SHA = %s, want %s", gotSHA, resultCommit)
	}
	var pubSummary outputSummary
	if err := json.Unmarshal(pubOut.Bytes(), &pubSummary); err != nil {
		t.Fatal(err)
	}
	if pubSummary.RemoteState != string(publication.StatePRReady) || !pubSummary.Draft || pubSummary.PullRequest == nil || pubSummary.PullRequest.Number != 42 {
		t.Fatalf("unexpected publish summary: %+v", pubSummary)
	}
	verifyStore, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	persistedRef, err := verifyStore.GetGitRef(ctx, task.ID, attempt.ID)
	_ = verifyStore.Close()
	if err != nil || persistedRef.RemoteState != string(publication.StatePRReady) || persistedRef.PullRequestURL != "https://example.invalid/octocat/demo/pull/42" {
		t.Fatalf("persisted git ref = %+v, err=%v", persistedRef, err)
	}

	// 3. Reconcile finds existing PR without calling git push (even with invalid remote path).
	var recOut bytes.Buffer
	err = run(ctx, []string{
		"--db", dbPath,
		"--custody-root", tmp,
		"--task", task.ID,
		"--confirm",
		"--reconcile",
		"--github-token-file", tokenFile,
		"--github-api-url", api.URL,
	}, makeDeps(&recOut, filepath.Join(tmp, "nonexistent-remote.git")))
	if err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	var recSummary outputSummary
	if err := json.Unmarshal(recOut.Bytes(), &recSummary); err != nil {
		t.Fatal(err)
	}
	if recSummary.Mode != "reconcile" || recSummary.RemoteState != string(publication.StatePRReady) || recSummary.PullRequest == nil || recSummary.PullRequest.Number != 42 {
		t.Fatalf("unexpected reconcile summary: %+v", recSummary)
	}
}

// A task pinned to a commit ID names no branch, so publication must stop before
// the push unless the operator names the PR base branch.
func TestCodexPublishCommitBaseRefNeedsExplicitBaseBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()

	bareRemote := filepath.Join(tmp, "remote.git")
	custodyBare := filepath.Join(tmp, "custody-bare.git")
	work := filepath.Join(tmp, "work")
	runGit(t, tmp, "init", "--bare", bareRemote)
	runGit(t, tmp, "init", "--initial-branch=main", work)
	runGit(t, work, "config", "user.name", "Test User")
	runGit(t, work, "config", "user.email", "test@example.invalid")
	runGit(t, work, "commit", "--allow-empty", "--no-gpg-sign", "-m", "base")
	baseCommit := strings.TrimSpace(runGit(t, work, "rev-parse", "HEAD"))
	runGit(t, work, "commit", "--allow-empty", "--no-gpg-sign", "-m", "change")
	resultCommit := strings.TrimSpace(runGit(t, work, "rev-parse", "HEAD"))
	runGit(t, work, "clone", "--bare", work, custodyBare)

	dbPath := filepath.Join(tmp, "controller.sqlite")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	task := domain.NewTask("task-pub-sha", "octocat/demo", baseCommit, "Publish from a pinned commit", "idem-pub-sha")
	attempt, binding, sealed, custodyRef := setupCompletedPublishFixture(t, st, task, baseCommit, resultCommit)
	st.Close()

	var apiCalls int
	var postedBase any
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls++
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte("[]"))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		postedBase = payload["base"]
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number":   7,
			"html_url": "https://example.invalid/octocat/demo/pull/7",
			"head":     map[string]any{"ref": payload["head"]},
			"base":     map[string]any{"ref": payload["base"]},
		})
	}))
	defer api.Close()

	var out bytes.Buffer
	deps := dependencies{
		openStore: store.Open,
		openCustody: func(string, string, uint32, ...controllercustody.Limits) (custodyReader, error) {
			return &fakeCustody{
				receipt: controllercustody.Receipt{Version: 1, Reference: custodyRef, SpecSHA256: binding.SpecSHA256, Revision: 1, Sealed: sealed},
				diff:    controllercustody.AttemptDiff{BaseCommit: baseCommit, CommitSHA: resultCommit},
			}, nil
		},
		custodyRepoDir: func(string, string, int64) string { return custodyBare },
		remoteURL:      func(string, string) (string, error) { return bareRemote, nil },
		httpClient:     api.Client(),
		getenv: func(name string) string {
			if name == "GITHUB_TOKEN" {
				return "test-token"
			}
			return ""
		},
		stdout: &out,
	}
	base := []string{"--db", dbPath, "--custody-root", tmp, "--task", task.ID, "--github-api-url", api.URL}
	remoteBranch := "refs/heads/codex/" + task.ID + "/" + attempt.ID

	for _, mode := range [][]string{nil, {"--confirm"}, {"--confirm", "--reconcile"}} {
		out.Reset()
		err := run(ctx, append(append([]string{}, base...), mode...), deps)
		if err == nil || !strings.Contains(err.Error(), "--base-branch") {
			t.Errorf("mode %v: error = %v, want a refusal naming --base-branch", mode, err)
		}
		if out.Len() != 0 {
			t.Errorf("mode %v: refused run wrote a summary: %s", mode, out.String())
		}
	}
	if refs := runGit(t, bareRemote, "for-each-ref"); refs != "" {
		t.Errorf("refused publication pushed to the remote: %s", refs)
	}
	if apiCalls != 0 {
		t.Errorf("refused publication made %d API calls (posted base %v)", apiCalls, postedBase)
	}
	if t.Failed() {
		return
	}

	if err := run(ctx, append(append([]string{}, base...), "--confirm", "--base-branch", "main"), deps); err != nil {
		t.Fatalf("publish with an explicit base branch: %v", err)
	}
	if postedBase != "main" {
		t.Fatalf("PR base = %v, want main", postedBase)
	}
	if got := strings.TrimSpace(runGit(t, bareRemote, "rev-parse", remoteBranch)); got != resultCommit {
		t.Fatalf("remote branch SHA = %s, want %s", got, resultCommit)
	}
}

func TestDefaultBaseBranch(t *testing.T) {
	t.Parallel()
	shortID := strings.Repeat("ab", 20)
	longID := strings.Repeat("cd", 32)
	for _, tc := range []struct {
		name, requested, canonical, want string
		refused                          bool
	}{
		{name: "short branch", requested: "main", canonical: "refs/heads/main", want: "main"},
		{name: "full branch ref", requested: "refs/heads/release/1", canonical: "refs/heads/release/1", want: "release/1"},
		{name: "default branch", requested: "HEAD", canonical: "refs/heads/trunk", want: "trunk"},
		{name: "commit-shaped branch", requested: "refs/heads/" + shortID, canonical: "refs/heads/" + shortID, want: shortID},
		{name: "short hex branch", requested: "abcdef1", canonical: "refs/heads/abcdef1", want: "abcdef1"},
		{name: "sha1 commit", requested: shortID, canonical: shortID, refused: true},
		{name: "upper-case commit", requested: strings.ToUpper(shortID), canonical: shortID, refused: true},
		{name: "sha256 commit", requested: longID, canonical: longID, refused: true},
	} {
		got, err := defaultBaseBranch(workerprotocol.Spec{RequestedRef: tc.requested, CanonicalRef: tc.canonical})
		if (err != nil) != tc.refused || got != tc.want {
			t.Errorf("%s: defaultBaseBranch = (%q, %v), want %q, refused %v", tc.name, got, err, tc.want, tc.refused)
		}
	}
}

func TestCodexPublishRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()

	dbPath := filepath.Join(tmp, "controller.sqlite")
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	task := domain.NewTask("task-refuse-1", "octocat/demo", "main", "Incomplete task", "idem-refuse-1")
	if _, _, err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// --reconcile without --confirm
	err = run(ctx, []string{"--db", dbPath, "--custody-root", tmp, "--task", task.ID, "--reconcile"}, defaultDependencies())
	if err == nil || !strings.Contains(err.Error(), "--reconcile requires --confirm") {
		t.Fatalf("expected --reconcile refusal, got %v", err)
	}

	// Non-SUCCEEDED task refused
	err = run(ctx, []string{"--db", dbPath, "--custody-root", tmp, "--task", task.ID}, defaultDependencies())
	if err == nil || !strings.Contains(err.Error(), "only SUCCEEDED tasks") {
		t.Fatalf("expected non-SUCCEEDED refusal, got %v", err)
	}

	// Non-HTTPS git base URL & non-loopback HTTP API URL refused
	if _, err := githubRemoteURL("http://github.com", "octocat/demo"); err == nil {
		t.Fatalf("expected non-HTTPS git base URL refusal")
	}
	if err := validateAPIBaseURL("http://example.invalid"); err == nil {
		t.Fatalf("expected non-loopback HTTP API URL refusal")
	}

	// Missing token when --confirm=true
	if _, err := loadGitHubToken("", func(string) string { return "" }); err == nil {
		t.Fatalf("expected missing token refusal")
	}

	// UTF-8 BOM is stripped from both env and token file
	if got, err := loadGitHubToken("", func(string) string { return "\ufeffbom_env_tok\r\n" }); err != nil || got != "bom_env_tok" {
		t.Fatalf("BOM env token = (%q, %v), want bom_env_tok", got, err)
	}
	bomToken := filepath.Join(tmp, "bom-token")
	if err := os.WriteFile(bomToken, []byte("\xef\xbb\xbfbom_file_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := loadGitHubToken(bomToken, func(string) string { return "" }); err != nil || got != "bom_file_tok" {
		t.Fatalf("BOM file token = (%q, %v), want bom_file_tok", got, err)
	}

	// Symlink token file refused
	realToken := filepath.Join(tmp, "real-token")
	if err := os.WriteFile(realToken, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	symToken := filepath.Join(tmp, "sym-token")
	if err := os.Symlink(realToken, symToken); err == nil {
		if _, err := loadGitHubToken(symToken, func(string) string { return "" }); err == nil {
			t.Fatalf("expected symlink token refusal")
		}
	}

	// Overly permissive token file refused on POSIX
	if runtime.GOOS != "windows" {
		wideToken := filepath.Join(tmp, "wide-token")
		if err := os.WriteFile(wideToken, []byte("tok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := loadGitHubToken(wideToken, func(string) string { return "" }); err == nil {
			t.Fatalf("expected 0644 token refusal")
		}
	}
}

func setupCompletedPublishFixture(t *testing.T, st *store.Store, task domain.Task, baseCommit, resultCommit string) (domain.Attempt, workerprotocol.Binding, workerprotocol.SealedResult, string) {
	t.Helper()
	ctx := context.Background()

	if _, _, err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	_, attempt, err := st.StartAttempt(ctx, task.ID, "default")
	if err != nil {
		t.Fatalf("StartAttempt: %v", err)
	}
	for _, s := range []domain.TaskState{domain.TaskWaitingForCapacity, domain.TaskQueued, domain.TaskDispatched} {
		if err := st.AdvanceTaskState(ctx, task.ID, s); err != nil {
			t.Fatalf("AdvanceTaskState(%s): %v", s, err)
		}
	}
	if err := st.AdvanceAttemptLifecycle(ctx, task.ID, attempt.ID, domain.TaskRunning, domain.AttemptStarting); err != nil {
		t.Fatalf("AdvanceAttemptLifecycle(STARTING): %v", err)
	}
	if err := st.AdvanceAttemptLifecycle(ctx, task.ID, attempt.ID, domain.TaskRunning, domain.AttemptRunning); err != nil {
		t.Fatalf("AdvanceAttemptLifecycle(RUNNING): %v", err)
	}

	// Mirror the source resolver: a commit ID stays the canonical ref itself,
	// everything else resolves to a branch.
	canonicalRef := "refs/heads/" + task.BaseRef
	if strings.EqualFold(task.BaseRef, baseCommit) {
		canonicalRef = baseCommit
	}
	branch := workerprotocol.ExpectedBranch(task.ID, attempt.ID)
	validationCmd := []string{"go", "test", "./..."}
	if _, _, err := st.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{
		ID:                "spec-" + attempt.ID,
		TaskID:            task.ID,
		AttemptID:         attempt.ID,
		Branch:            branch,
		ValidationCommand: validationCmd,
	}); err != nil {
		t.Fatalf("EnsureAttemptExecutionSpec: %v", err)
	}

	spec := workerprotocol.Spec{
		Version:             workerprotocol.Version,
		TaskID:              task.ID,
		AttemptID:           attempt.ID,
		Repository:          task.Repository,
		RepositoryIdentity:  "sha256:" + strings.Repeat("a", 64),
		RequestedRef:        task.BaseRef,
		CanonicalRef:        canonicalRef,
		BaseCommit:          baseCommit,
		ObjectFormat:        "sha1",
		Branch:              branch,
		ValidationCommand:   validationCmd,
		InitialPromptSHA256: workerprotocol.Hash([]byte(task.Objective)),
		RouteSHA256:         strings.Repeat("b", 64),
	}
	if _, _, err := st.PinExecutionInput(ctx, spec, task.Objective, "key-1", strings.Repeat("e", 64)); err != nil {
		t.Fatalf("PinExecutionInput: %v", err)
	}
	if _, _, err := st.RecordExecutionHandle(ctx, task.ID, attempt.ID, "k3s-pod", "job-1", "RUNNING"); err != nil {
		t.Fatalf("RecordExecutionHandle: %v", err)
	}
	pinned, err := st.PinExecutionTarget(ctx, task.ID, attempt.ID, "job-1", "job-uid-1", "pod-1", "pod-uid-1")
	if err != nil {
		t.Fatalf("PinExecutionTarget: %v", err)
	}
	turn, _, err := st.BeginInitialTurn(ctx, task.ID, attempt.ID)
	if err != nil {
		t.Fatalf("BeginInitialTurn: %v", err)
	}
	exitZero := 0
	if err := st.SettleExecutionTurn(ctx, workerprotocol.TurnReceipt{
		Version:            workerprotocol.Version,
		Binding:            pinned.Binding,
		OperationID:        turn.Request.OperationID,
		Revision:           turn.Request.Revision,
		State:              workerprotocol.Succeeded,
		ThreadID:           "thread-1",
		CommitSHA:          resultCommit,
		ValidationExitCode: &exitZero,
	}); err != nil {
		t.Fatalf("SettleExecutionTurn: %v", err)
	}
	sealReq, _, err := st.BeginExecutionSeal(ctx, task.ID, attempt.ID, turn.Request.Revision)
	if err != nil {
		t.Fatalf("BeginExecutionSeal: %v", err)
	}
	sealed := workerprotocol.SealedResult{
		Version:            workerprotocol.Version,
		Binding:            pinned.Binding,
		Revision:           sealReq.Revision,
		TurnID:             sealReq.TurnID,
		SealID:             sealReq.OperationID,
		State:              workerprotocol.Succeeded,
		ValidationExitCode: 0,
		ValidationSHA256:   spec.ValidationDigest(),
		Artifact: workerprotocol.Artifact{
			Base:         baseCommit,
			Result:       resultCommit,
			ObjectFormat: "sha1",
			Ref:          branch,
			SHA256:       strings.Repeat("d", 64),
			Size:         128,
		},
	}
	if err := st.SettleExecutionSeal(ctx, sealed); err != nil {
		t.Fatalf("SettleExecutionSeal: %v", err)
	}
	receipt := controllercustody.Receipt{
		Version:    1,
		SpecSHA256: pinned.Binding.SpecSHA256,
		Revision:   sealReq.Revision,
		Sealed:     sealed,
	}
	rawReceipt, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(rawReceipt)
	custodyRef := "lc-" + hex.EncodeToString(sum[:])

	if err := st.RecordExecutionCustody(ctx, sealed, custodyRef); err != nil {
		t.Fatalf("RecordExecutionCustody: %v", err)
	}
	if _, err := st.RecordVerifiedCompletion(ctx, task.ID, attempt.ID, branch, validationCmd, resultCommit, custodyRef); err != nil {
		t.Fatalf("RecordVerifiedCompletion: %v", err)
	}
	if err := st.AdvanceTaskState(ctx, task.ID, domain.TaskValidating); err != nil {
		t.Fatalf("AdvanceTaskState(VALIDATING): %v", err)
	}
	if err := st.AdvanceTaskState(ctx, task.ID, domain.TaskPublishing); err != nil {
		t.Fatalf("AdvanceTaskState(PUBLISHING): %v", err)
	}
	if err := st.FinalizeAttemptSuccess(ctx, task.ID, attempt.ID); err != nil {
		t.Fatalf("FinalizeAttemptSuccess: %v", err)
	}
	return attempt, pinned.Binding, sealed, custodyRef
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return string(out)
}
