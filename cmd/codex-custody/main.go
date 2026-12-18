// Command codex-custody inspects Controller custody disk usage and safely prunes
// settled terminal custody entries only after explicit operator confirmation.
package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	defaultDBPath     = "/var/lib/codex-controller/controller.sqlite"
	defaultQuotaBytes = int64(2) << 30
)

type config struct {
	dbPath          string
	executionConfig string
	custodyRoot     string
	quotaBytes      int64
	maxUsagePct     float64
	checkInvariants bool
	promOut         string
	prune           bool
	olderThan       time.Duration
	keepLatest      int
	confirm         bool
}

type executionFileConfig struct {
	CustodyRoot   string `json:"custody_root"`
	CustodyLimits struct {
		QuotaBytes         int64 `json:"QuotaBytes"`
		RetainedQuotaBytes int64 `json:"RetainedQuotaBytes"`
	} `json:"custody_limits"`
}

type dbBinding struct {
	TaskID    string
	AttemptID string
	TaskState string
}

type dbInvariants struct {
	UnknownAttempts int
	OpenRelease     int
	CapacityNodes   int
	TaskCounts      map[string]int
}

type keyRecord struct {
	Key       string    `json:"key"`
	TaskID    string    `json:"task_id,omitempty"`
	AttemptID string    `json:"attempt_id,omitempty"`
	TaskState string    `json:"task_state,omitempty"`
	Settled   bool      `json:"settled"`
	SizeBytes int64     `json:"size_bytes"`
	ModTime   time.Time `json:"mod_time"`
}

type outputSummary struct {
	Mode            string      `json:"mode"`
	Confirmed       bool        `json:"confirmed"`
	CustodyRoot     string      `json:"custody_root"`
	QuotaBytes      int64       `json:"quota_bytes"`
	TotalBytes      int64       `json:"total_bytes"`
	UsagePercent    float64     `json:"usage_percent"`
	TotalKeys       int         `json:"total_keys"`
	SettledKeys     int         `json:"settled_keys"`
	LiveKeys        int         `json:"live_keys"`
	KeptKeys        int         `json:"kept_keys"`
	DeletedKeys     int         `json:"deleted_keys"`
	ReclaimedBytes  int64       `json:"reclaimed_bytes"`
	UnknownAttempts *int        `json:"unknown_attempts,omitempty"`
	OpenRelease     *int        `json:"open_release,omitempty"`
	CapacityNodes   *int        `json:"capacity_nodes,omitempty"`
	Candidates      []keyRecord `json:"candidates,omitempty"`
	Keys            []keyRecord `json:"keys,omitempty"`
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Getenv, os.Stdout, time.Now); err != nil {
		fmt.Fprintf(os.Stderr, "codex-custody: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer, nowFn func() time.Time) error {
	cfg, err := parseFlags(args, getenv)
	if err != nil {
		return err
	}
	if cfg.confirm && !cfg.prune {
		return errors.New("--confirm requires --prune")
	}
	if cfg.keepLatest < 0 {
		return errors.New("--keep-latest must be >= 0")
	}
	if cfg.olderThan < 0 {
		return errors.New("--older-than must be >= 0")
	}
	if cfg.maxUsagePct < 0 || cfg.maxUsagePct > 100 {
		return errors.New("--max-usage-pct must be within [0, 100]")
	}

	if cfg.executionConfig != "" {
		raw, err := os.ReadFile(cfg.executionConfig)
		if err != nil {
			return fmt.Errorf("read execution config: %w", err)
		}
		var ec executionFileConfig
		if err := json.Unmarshal(raw, &ec); err != nil {
			return fmt.Errorf("decode execution config: %w", err)
		}
		if cfg.custodyRoot == "" {
			cfg.custodyRoot = ec.CustodyRoot
		}
		if cfg.quotaBytes == 0 {
			cfg.quotaBytes = ec.CustodyLimits.QuotaBytes + ec.CustodyLimits.RetainedQuotaBytes
		}
	}
	if cfg.custodyRoot == "" {
		return errors.New("--custody-root (or --execution-config with custody_root) is required")
	}
	if cfg.quotaBytes <= 0 {
		cfg.quotaBytes = defaultQuotaBytes
	}

	bindings, inv, err := loadBindingsAndInvariants(ctx, cfg.dbPath, cfg.checkInvariants || cfg.promOut != "")
	if err != nil {
		return err
	}

	unlock, err := lockCustodyRoot(ctx, cfg.custodyRoot)
	if err != nil {
		return err
	}
	defer unlock()

	records, totalBytes, err := scanCustodyKeys(cfg.custodyRoot, bindings)
	if err != nil {
		return err
	}

	var settledCount, liveCount int
	var settled []keyRecord
	for _, r := range records {
		if r.Settled {
			settledCount++
			settled = append(settled, r)
		} else {
			liveCount++
		}
	}

	summary := outputSummary{
		Mode:         "status",
		Confirmed:    cfg.confirm,
		CustodyRoot:  cfg.custodyRoot,
		QuotaBytes:   cfg.quotaBytes,
		TotalBytes:   totalBytes,
		UsagePercent: roundTwoDecimals(float64(totalBytes) * 100 / float64(cfg.quotaBytes)),
		TotalKeys:    len(records),
		SettledKeys:  settledCount,
		LiveKeys:     liveCount,
		KeptKeys:     len(records),
		Keys:         records,
	}

	if cfg.checkInvariants {
		summary.UnknownAttempts = &inv.UnknownAttempts
		summary.OpenRelease = &inv.OpenRelease
		summary.CapacityNodes = &inv.CapacityNodes
	}

	if !cfg.prune {
		if cfg.promOut != "" {
			if err := writePromMetrics(cfg.promOut, summary, inv, nowFn().UTC()); err != nil {
				return err
			}
		}
		if err := writeJSON(stdout, summary); err != nil {
			return err
		}
		return enforceThresholds(cfg, summary, inv)
	}

	sort.Slice(settled, func(i, j int) bool {
		if !settled[i].ModTime.Equal(settled[j].ModTime) {
			return settled[i].ModTime.After(settled[j].ModTime)
		}
		return settled[i].Key < settled[j].Key
	})

	now := nowFn().UTC()
	var candidates []keyRecord
	for i, r := range settled {
		if i < cfg.keepLatest {
			continue
		}
		if r.TaskState != "" && !isTerminalTaskState(r.TaskState) {
			continue
		}
		if now.Sub(r.ModTime) < cfg.olderThan {
			continue
		}
		candidates = append(candidates, r)
	}

	summary.Candidates = candidates
	summary.KeptKeys = len(records) - len(candidates)
	summary.Keys = nil

	if !cfg.confirm {
		summary.Mode = "prune-dry-run"
		return writeJSON(stdout, summary)
	}

	summary.Mode = "prune"
	for _, c := range candidates {
		target := filepath.Join(cfg.custodyRoot, c.Key)
		if err := os.RemoveAll(target); err != nil {
			return fmt.Errorf("remove custody key %s: %w", c.Key, err)
		}
		summary.DeletedKeys++
		summary.ReclaimedBytes += c.SizeBytes
	}
	summary.TotalBytes -= summary.ReclaimedBytes
	summary.TotalKeys -= summary.DeletedKeys
	summary.SettledKeys -= summary.DeletedKeys
	summary.UsagePercent = roundTwoDecimals(float64(summary.TotalBytes) * 100 / float64(cfg.quotaBytes))

	if cfg.promOut != "" {
		if err := writePromMetrics(cfg.promOut, summary, inv, nowFn().UTC()); err != nil {
			return err
		}
	}
	if err := writeJSON(stdout, summary); err != nil {
		return err
	}
	return enforceThresholds(cfg, summary, inv)
}

func enforceThresholds(cfg config, summary outputSummary, inv dbInvariants) error {
	if cfg.maxUsagePct > 0 && summary.UsagePercent >= cfg.maxUsagePct {
		return fmt.Errorf("custody usage %.2f%% reached threshold %.2f%%", summary.UsagePercent, cfg.maxUsagePct)
	}
	if cfg.checkInvariants && (inv.UnknownAttempts > 0 || inv.OpenRelease > 0) {
		return fmt.Errorf("database invariants failed: unknown_attempts=%d open_release=%d", inv.UnknownAttempts, inv.OpenRelease)
	}
	return nil
}

func parseFlags(args []string, getenv func(string) string) (config, error) {
	dbDefault := strings.TrimSpace(getenv("CODEX_CONTROLLER_DB"))
	if dbDefault == "" {
		dbDefault = defaultDBPath
	}
	cfg := config{
		dbPath:          dbDefault,
		executionConfig: strings.TrimSpace(getenv("CODEX_CONTROLLER_EXECUTION_CONFIG")),
		olderThan:       168 * time.Hour,
		keepLatest:      5,
	}
	fs := flag.NewFlagSet("codex-custody", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&cfg.dbPath, "db", cfg.dbPath, "Path to controller SQLite database")
	fs.StringVar(&cfg.executionConfig, "execution-config", cfg.executionConfig, "Path to controller execution JSON")
	fs.StringVar(&cfg.custodyRoot, "custody-root", "", "Path to controller custody root")
	fs.Int64Var(&cfg.quotaBytes, "quota-bytes", 0, "Custody byte quota override")
	fs.Float64Var(&cfg.maxUsagePct, "max-usage-pct", 0, "Fail if custody usage reaches this percentage (0 disables)")
	fs.BoolVar(&cfg.checkInvariants, "check-invariants", false, "Verify SQLite unknown_attempts=0 and open_release=0")
	fs.StringVar(&cfg.promOut, "prom-out", "", "Optional path to atomically write Prometheus textfile metrics")
	fs.BoolVar(&cfg.prune, "prune", false, "Identify (and with --confirm, remove) stale settled custody keys")
	fs.DurationVar(&cfg.olderThan, "older-than", cfg.olderThan, "Minimum age of settled keys eligible for pruning")
	fs.IntVar(&cfg.keepLatest, "keep-latest", cfg.keepLatest, "Minimum number of newest settled keys to retain")
	fs.BoolVar(&cfg.confirm, "confirm", false, "Actually delete candidates selected by --prune (default false: dry-run)")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func loadBindingsAndInvariants(ctx context.Context, dbPath string, loadInvariants bool) (map[string]dbBinding, dbInvariants, error) {
	out := make(map[string]dbBinding)
	inv := dbInvariants{TaskCounts: make(map[string]int)}
	if dbPath == "" {
		if loadInvariants {
			return nil, inv, errors.New("--check-invariants and --prom-out require a valid --db path")
		}
		return out, inv, nil
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, inv, fmt.Errorf("stat controller database: %w", err)
	}
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout%3d5000&_pragma=query_only%3dON")
	if err != nil {
		return nil, inv, fmt.Errorf("open controller database: %w", err)
	}
	defer db.Close()

	rows, err := db.QueryContext(ctx, `
		SELECT ei.task_id, ei.attempt_id, ei.spec_sha256, ei.revision, COALESCE(t.state, '')
		FROM execution_inputs ei
		LEFT JOIN tasks t ON t.id = ei.task_id`)
	if err != nil {
		return nil, inv, fmt.Errorf("query execution inputs: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var taskID, attemptID, specSHA, state string
		var rev int64
		if err := rows.Scan(&taskID, &attemptID, &specSHA, &rev, &state); err != nil {
			return nil, inv, fmt.Errorf("scan execution input: %w", err)
		}
		key := custodyKey(specSHA, rev)
		out[key] = dbBinding{TaskID: taskID, AttemptID: attemptID, TaskState: state}
	}
	if err := rows.Err(); err != nil {
		return nil, inv, fmt.Errorf("iterate execution inputs: %w", err)
	}
	if loadInvariants {
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM task_attempts WHERE state='UNKNOWN'`).Scan(&inv.UnknownAttempts); err != nil {
			return nil, inv, fmt.Errorf("query unknown_attempts: %w", err)
		}
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM release_progress WHERE state!='COMPLETED'`).Scan(&inv.OpenRelease); err != nil {
			return nil, inv, fmt.Errorf("query open_release: %w", err)
		}
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM capacity_nodes`).Scan(&inv.CapacityNodes); err != nil {
			return nil, inv, fmt.Errorf("query capacity_nodes: %w", err)
		}
		taskRows, err := db.QueryContext(ctx, `SELECT state, count(*) FROM tasks GROUP BY state`)
		if err != nil {
			return nil, inv, fmt.Errorf("query task counts: %w", err)
		}
		defer taskRows.Close()
		for taskRows.Next() {
			var state string
			var cnt int
			if err := taskRows.Scan(&state, &cnt); err != nil {
				return nil, inv, fmt.Errorf("scan task count: %w", err)
			}
			inv.TaskCounts[state] = cnt
		}
		if err := taskRows.Err(); err != nil {
			return nil, inv, fmt.Errorf("iterate task counts: %w", err)
		}
	}
	return out, inv, nil
}

func custodyKey(specSHA string, revision int64) string {
	sum := sha256.Sum256([]byte("controller-custody-v1\x00" + specSHA + "\x00" + strconv.FormatInt(revision, 10)))
	return hex.EncodeToString(sum[:])
}

func scanCustodyKeys(root string, bindings map[string]dbBinding) ([]keyRecord, int64, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, 0, fmt.Errorf("read custody root: %w", err)
	}
	var totalBytes int64
	var records []keyRecord
	for _, entry := range entries {
		name := entry.Name()
		if !entry.IsDir() || !isHex64(name) {
			continue
		}
		keyPath := filepath.Join(root, name)
		info, err := entry.Info()
		if err != nil {
			return nil, 0, fmt.Errorf("stat custody key %s: %w", name, err)
		}
		size, err := dirSizeBytes(keyPath)
		if err != nil {
			return nil, 0, fmt.Errorf("measure custody key %s: %w", name, err)
		}
		settled := fileExists(filepath.Join(keyPath, "receipt.json")) || fileExists(filepath.Join(keyPath, "invalid.json"))
		b := bindings[name]
		rec := keyRecord{
			Key:       name,
			TaskID:    b.TaskID,
			AttemptID: b.AttemptID,
			TaskState: b.TaskState,
			Settled:   settled,
			SizeBytes: size,
			ModTime:   info.ModTime().UTC(),
		}
		records = append(records, rec)
		totalBytes += size
	}
	sort.Slice(records, func(i, j int) bool {
		if !records[i].ModTime.Equal(records[j].ModTime) {
			return records[i].ModTime.After(records[j].ModTime)
		}
		return records[i].Key < records[j].Key
	})
	return records, totalBytes, nil
}

func dirSizeBytes(path string) (int64, error) {
	var total int64
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

func fileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isTerminalTaskState(state string) bool {
	switch state {
	case "SUCCEEDED", "FAILED", "BLOCKED", "CANCELLED":
		return true
	default:
		return false
	}
}

func roundTwoDecimals(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writePromMetrics(path string, s outputSummary, inv dbInvariants, ts time.Time) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create prom dir: %w", err)
	}
	var b strings.Builder
	b.WriteString("# HELP codex_controller_custody_bytes Total retained bytes in Controller custody root.\n")
	b.WriteString("# TYPE codex_controller_custody_bytes gauge\n")
	fmt.Fprintf(&b, "codex_controller_custody_bytes %d\n", s.TotalBytes)
	b.WriteString("# HELP codex_controller_custody_quota_bytes Configured custody byte quota.\n")
	b.WriteString("# TYPE codex_controller_custody_quota_bytes gauge\n")
	fmt.Fprintf(&b, "codex_controller_custody_quota_bytes %d\n", s.QuotaBytes)
	b.WriteString("# HELP codex_controller_custody_usage_percent Percentage of custody quota used.\n")
	b.WriteString("# TYPE codex_controller_custody_usage_percent gauge\n")
	fmt.Fprintf(&b, "codex_controller_custody_usage_percent %.2f\n", s.UsagePercent)
	b.WriteString("# HELP codex_controller_custody_keys Number of custody keys by settled state.\n")
	b.WriteString("# TYPE codex_controller_custody_keys gauge\n")
	fmt.Fprintf(&b, "codex_controller_custody_keys{state=\"settled\"} %d\n", s.SettledKeys)
	fmt.Fprintf(&b, "codex_controller_custody_keys{state=\"live\"} %d\n", s.LiveKeys)
	b.WriteString("# HELP codex_controller_unknown_attempts Attempts currently in UNKNOWN state.\n")
	b.WriteString("# TYPE codex_controller_unknown_attempts gauge\n")
	fmt.Fprintf(&b, "codex_controller_unknown_attempts %d\n", inv.UnknownAttempts)
	b.WriteString("# HELP codex_controller_open_release Non-completed release_progress rows.\n")
	b.WriteString("# TYPE codex_controller_open_release gauge\n")
	fmt.Fprintf(&b, "codex_controller_open_release %d\n", inv.OpenRelease)
	b.WriteString("# HELP codex_controller_capacity_nodes Active capacity_nodes rows.\n")
	b.WriteString("# TYPE codex_controller_capacity_nodes gauge\n")
	fmt.Fprintf(&b, "codex_controller_capacity_nodes %d\n", inv.CapacityNodes)
	b.WriteString("# HELP codex_controller_tasks_total Controller tasks by lifecycle state.\n")
	b.WriteString("# TYPE codex_controller_tasks_total gauge\n")
	states := make([]string, 0, len(inv.TaskCounts))
	for st := range inv.TaskCounts {
		states = append(states, st)
	}
	sort.Strings(states)
	for _, st := range states {
		fmt.Fprintf(&b, "codex_controller_tasks_total{state=%q} %d\n", st, inv.TaskCounts[st])
	}
	b.WriteString("# HELP codex_controller_custody_check_timestamp_seconds Unix timestamp of last custody metric check.\n")
	b.WriteString("# TYPE codex_controller_custody_check_timestamp_seconds gauge\n")
	fmt.Fprintf(&b, "codex_controller_custody_check_timestamp_seconds %d\n", ts.Unix())

	tmp := fmt.Sprintf("%s.tmp.%d", path, os.Getpid())
	if err := os.WriteFile(tmp, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write temp prom file: %w", err)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("chmod temp prom file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename temp prom file: %w", err)
	}
	return nil
}
