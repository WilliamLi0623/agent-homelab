package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func TestCodexCustodyStatusAndPruneSafety(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmp := t.TempDir()

	dbPath := filepath.Join(tmp, "controller.sqlite")
	custodyRoot := filepath.Join(tmp, "custody")
	if err := os.MkdirAll(custodyRoot, 0o700); err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Key 1: old settled key on SUCCEEDED task -> prunable.
	oldSucceededKey, spec1 := createCustodyTestTask(t, st, "task-old-ok", domain.TaskSucceeded)
	writeCustodyKeyDir(t, custodyRoot, oldSucceededKey, true, 4096, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))

	// Key 2: newest settled key -> kept by --keep-latest=1 even if old.
	newSettledKey, spec2 := createCustodyTestTask(t, st, "task-keep-new", domain.TaskSucceeded)
	writeCustodyKeyDir(t, custodyRoot, newSettledKey, true, 2048, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC))

	// Key 3: live (unsettled) key -> never pruned even if very old.
	liveKey, _ := createCustodyTestTask(t, st, "task-live", domain.TaskRunning)
	writeCustodyKeyDir(t, custodyRoot, liveKey, false, 1024, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))

	// Key 4: orphan settled old key (e.g. legacy deleted task) -> prunable.
	orphanOldKey := strings.Repeat("f", 64)
	writeCustodyKeyDir(t, custodyRoot, orphanOldKey, true, 512, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC))

	_ = spec1
	_ = spec2

	fixedNow := func() time.Time { return time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC) }
	noEnv := func(string) string { return "" }

	// 1. Status mode reports all 4 keys accurately.
	var statusBuf bytes.Buffer
	if err := run(ctx, []string{"--db", dbPath, "--custody-root", custodyRoot, "--quota-bytes", "10000"}, noEnv, &statusBuf, fixedNow); err != nil {
		t.Fatalf("status failed: %v", err)
	}
	var statusOut outputSummary
	if err := json.Unmarshal(statusBuf.Bytes(), &statusOut); err != nil {
		t.Fatal(err)
	}
	if statusOut.Mode != "status" || statusOut.TotalKeys != 4 || statusOut.SettledKeys != 3 || statusOut.LiveKeys != 1 || statusOut.TotalBytes != 7680 {
		t.Fatalf("unexpected status summary: %+v", statusOut)
	}

	// 2. --prune dry-run selects 2 candidates and deletes nothing.
	var dryBuf bytes.Buffer
	if err := run(ctx, []string{"--db", dbPath, "--custody-root", custodyRoot, "--prune", "--older-than", "168h", "--keep-latest", "1"}, noEnv, &dryBuf, fixedNow); err != nil {
		t.Fatalf("prune dry-run failed: %v", err)
	}
	var dryOut outputSummary
	if err := json.Unmarshal(dryBuf.Bytes(), &dryOut); err != nil {
		t.Fatal(err)
	}
	if dryOut.Mode != "prune-dry-run" || len(dryOut.Candidates) != 2 || dryOut.DeletedKeys != 0 {
		t.Fatalf("unexpected prune dry-run: %+v", dryOut)
	}
	if _, err := os.Stat(filepath.Join(custodyRoot, oldSucceededKey)); err != nil {
		t.Fatalf("dry-run unexpectedly removed key: %v", err)
	}

	// 3. --prune --confirm deletes ONLY oldSucceededKey and orphanOldKey.
	var pruneBuf bytes.Buffer
	if err := run(ctx, []string{"--db", dbPath, "--custody-root", custodyRoot, "--quota-bytes", "10000", "--prune", "--older-than", "168h", "--keep-latest", "1", "--confirm"}, noEnv, &pruneBuf, fixedNow); err != nil {
		t.Fatalf("prune confirm failed: %v", err)
	}
	var pruneOut outputSummary
	if err := json.Unmarshal(pruneBuf.Bytes(), &pruneOut); err != nil {
		t.Fatal(err)
	}
	if pruneOut.Mode != "prune" || pruneOut.DeletedKeys != 2 || pruneOut.ReclaimedBytes != 4608 || pruneOut.TotalKeys != 2 {
		t.Fatalf("unexpected prune confirm output: %+v", pruneOut)
	}
	if _, err := os.Stat(filepath.Join(custodyRoot, oldSucceededKey)); !os.IsNotExist(err) {
		t.Fatalf("expected oldSucceededKey deleted, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(custodyRoot, orphanOldKey)); !os.IsNotExist(err) {
		t.Fatalf("expected orphanOldKey deleted, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(custodyRoot, newSettledKey)); err != nil {
		t.Fatalf("newSettledKey unexpectedly removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(custodyRoot, liveKey)); err != nil {
		t.Fatalf("liveKey unexpectedly removed: %v", err)
	}

	// 4. --confirm without --prune refused.
	if err := run(ctx, []string{"--db", dbPath, "--custody-root", custodyRoot, "--confirm"}, noEnv, &pruneBuf, fixedNow); err == nil {
		t.Fatalf("expected --confirm without --prune refusal")
	}

	// 5. --check-invariants passes when clean and --prom-out writes Prometheus textfile metrics.
	promPath := filepath.Join(tmp, "metrics", "codex_homelab.prom")
	var invBuf bytes.Buffer
	if err := run(ctx, []string{"--db", dbPath, "--custody-root", custodyRoot, "--quota-bytes", "10000", "--max-usage-pct", "50", "--check-invariants", "--prom-out", promPath}, noEnv, &invBuf, fixedNow); err != nil {
		t.Fatalf("expected invariants & <50%% usage to pass, got %v", err)
	}
	var invOut outputSummary
	if err := json.Unmarshal(invBuf.Bytes(), &invOut); err != nil {
		t.Fatal(err)
	}
	if invOut.UnknownAttempts == nil || *invOut.UnknownAttempts != 0 || invOut.OpenRelease == nil || *invOut.OpenRelease != 0 || invOut.CapacityNodes == nil || *invOut.CapacityNodes != 0 {
		t.Fatalf("expected zero invariants in summary, got %+v", invOut)
	}
	promRaw, err := os.ReadFile(promPath)
	if err != nil {
		t.Fatalf("read prom-out: %v", err)
	}
	promText := string(promRaw)
	for _, want := range []string{
		"codex_controller_custody_bytes 3072",
		"codex_controller_custody_quota_bytes 10000",
		"codex_controller_custody_usage_percent 30.72",
		`codex_controller_custody_keys{state="settled"} 1`,
		`codex_controller_custody_keys{state="live"} 1`,
		"codex_controller_unknown_attempts 0",
		"codex_controller_open_release 0",
		"codex_controller_capacity_nodes 0",
		`codex_controller_tasks_total{state="RUNNING"} 1`,
		`codex_controller_tasks_total{state="CANCELLED"} 2`,
	} {
		if !strings.Contains(promText, want) {
			t.Fatalf("missing metric line %q in prom output:\n%s", want, promText)
		}
	}
	if err := run(ctx, []string{"--db", dbPath, "--custody-root", custodyRoot, "--quota-bytes", "10000", "--max-usage-pct", "30"}, noEnv, &invBuf, fixedNow); err == nil || !strings.Contains(err.Error(), "reached threshold") {
		t.Fatalf("expected max-usage-pct failure, got %v", err)
	}
}

func createCustodyTestTask(t *testing.T, st *store.Store, taskID string, finalState domain.TaskState) (string, workerprotocol.Spec) {
	t.Helper()
	ctx := context.Background()
	task := domain.NewTask(taskID, "octocat/demo", "main", "Test "+taskID, "idem-"+taskID)
	if _, _, err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	_, attempt, err := st.StartAttempt(ctx, task.ID, "default")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []domain.TaskState{domain.TaskWaitingForCapacity, domain.TaskQueued, domain.TaskDispatched} {
		if err := st.AdvanceTaskState(ctx, task.ID, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.AdvanceAttemptLifecycle(ctx, task.ID, attempt.ID, domain.TaskRunning, domain.AttemptStarting); err != nil {
		t.Fatal(err)
	}
	if err := st.AdvanceAttemptLifecycle(ctx, task.ID, attempt.ID, domain.TaskRunning, domain.AttemptRunning); err != nil {
		t.Fatal(err)
	}
	branch := workerprotocol.ExpectedBranch(task.ID, attempt.ID)
	if _, _, err := st.EnsureAttemptExecutionSpec(ctx, store.AttemptExecutionSpec{
		ID:                "spec-" + attempt.ID,
		TaskID:            task.ID,
		AttemptID:         attempt.ID,
		Branch:            branch,
		ValidationCommand: []string{"go", "test", "./..."},
	}); err != nil {
		t.Fatal(err)
	}
	baseSHA := strings.Repeat("a", 40)
	spec := workerprotocol.Spec{
		Version:             workerprotocol.Version,
		TaskID:              task.ID,
		AttemptID:           attempt.ID,
		Repository:          task.Repository,
		RepositoryIdentity:  "sha256:" + strings.Repeat("b", 64),
		RequestedRef:        "main",
		CanonicalRef:        "refs/heads/main",
		BaseCommit:          baseSHA,
		ObjectFormat:        "sha1",
		Branch:              branch,
		ValidationCommand:   []string{"go", "test", "./..."},
		InitialPromptSHA256: workerprotocol.Hash([]byte(task.Objective)),
		RouteSHA256:         strings.Repeat("c", 64),
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.PinExecutionInput(ctx, spec, task.Objective, "key-1", strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	if finalState == domain.TaskSucceeded {
		// Advance non-terminal up to PUBLISHING, then cancel or test via non-terminal RUNNING vs terminal states.
		// Using CancelTask gives terminal CANCELLED cleanly without needing full custody Retain fixture.
		if _, err := st.CancelTask(ctx, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	return custodyKey(digest, 1), spec
}

func writeCustodyKeyDir(t *testing.T, root, key string, settled bool, payloadBytes int, mtime time.Time) {
	t.Helper()
	dir := filepath.Join(root, key)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte("x"), payloadBytes)
	if err := os.WriteFile(filepath.Join(dir, "artifact.bundle"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if settled {
		if err := os.WriteFile(filepath.Join(dir, "receipt.json"), []byte{}, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(dir, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}
