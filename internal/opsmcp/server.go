// Package opsmcp implements the homelab-ops-mcp tool surface: worker
// instances through the Proxmox API (restricted token, pool codex-workers)
// and run operations through SSH to the forced-command homelab-run-agent.
//
// Source only: every external boundary (Proxmox HTTP, SSH executor) is an
// interface so tests use fakes. No real host, token or credential appears
// in source, docs or tests.
package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// PoolCodexWorkers is the only Proxmox pool this server touches.
	PoolCodexWorkers = "codex-workers"
	// TagWorker marks a guest as a scheduler-managed dynamic worker.
	TagWorker = "codex-worker"
	// CardTagPrefix prefixes the owning card tag: card-<id>.
	CardTagPrefix = "card-"

	// DynamicVMIDMin and DynamicVMIDMax bound worker VMIDs (H2).
	DynamicVMIDMin = 3000
	DynamicVMIDMax = 3899

	// ExitOutcomeUncertain is the process exit code when a mutating call
	// returns outcome_uncertain (H4). The operation must be settled by
	// reconcile only, never by repeating it.
	ExitOutcomeUncertain = 78
)

var (
	ErrVMIDRefused         = errors.New("vmid is refused: outside the dynamic worker range")
	ErrPoolMismatch        = errors.New("guest is not in pool codex-workers")
	ErrTagMismatch         = errors.New("guest lacks the required codex-worker/card tags")
	ErrInvalidArguments    = errors.New("invalid tool arguments")
	ErrNotFound            = errors.New("resource not found")
	ErrIdempotencyConflict = errors.New("idempotency key already used with different parameters")
	ErrOutcomeUncertain    = errors.New("outcome_uncertain")
	ErrLimitExceeded       = errors.New("deployment-configured limit exceeded")
	ErrUnknownUnresolved   = errors.New("unknown outcome must be reconciled before mutation")
)

// Profile is the worker size class.
type Profile string

const (
	ProfileStandard Profile = "standard"
	ProfileLarge    Profile = "large"
)

// WorkerStatus is the typed lifecycle state of a worker. Status decisions
// use exact typed comparisons only, never substring or text matching.
type WorkerStatus string

const (
	WorkerStatusCreating WorkerStatus = "creating"
	WorkerStatusRunning  WorkerStatus = "running"
	WorkerStatusStopped  WorkerStatus = "stopped"
	WorkerStatusUnknown  WorkerStatus = "unknown"
)

// ParseWorkerStatus accepts only exact typed status values. Anything else is
// unproven input and never settles or clears an operation.
func ParseWorkerStatus(raw string) (WorkerStatus, error) {
	switch WorkerStatus(raw) {
	case WorkerStatusCreating, WorkerStatusRunning, WorkerStatusStopped, WorkerStatusUnknown:
		return WorkerStatus(raw), nil
	default:
		return "", fmt.Errorf("%w: unproven worker status %q", ErrInvalidArguments, raw)
	}
}

// Harness selects the run-agent harness adapter.
type Harness string

const (
	HarnessCodex      Harness = "codex"
	HarnessClaudeCode Harness = "claude-code"
	HarnessOpencode   Harness = "opencode"
)

// RunStatus is the typed lifecycle state of a run. Exact values only.
type RunStatus string

const (
	RunStatusRunning  RunStatus = "running"
	RunStatusDone     RunStatus = "done"
	RunStatusFailed   RunStatus = "failed"
	RunStatusCanceled RunStatus = "canceled"
	RunStatusUnknown  RunStatus = "unknown"
)

// ParseRunStatus accepts only exact typed status values. A malformed or
// unproven reply never settles or clears an operation.
func ParseRunStatus(raw string) (RunStatus, error) {
	switch RunStatus(raw) {
	case RunStatusRunning, RunStatusDone, RunStatusFailed, RunStatusCanceled, RunStatusUnknown:
		return RunStatus(raw), nil
	default:
		return "", fmt.Errorf("%w: unproven run status %q", ErrInvalidArguments, raw)
	}
}

// ProxmoxGuest is the platform record for one guest.
type ProxmoxGuest struct {
	VMID    int
	Pool    string
	Tags    []string
	Status  WorkerStatus
	CardID  string
	Profile Profile
}

// ProxmoxAPI is the narrow Proxmox boundary. Implementations must refuse
// redirects on mutating calls (H4: redirect -> outcome_uncertain).
type ProxmoxAPI interface {
	ListWorkers(ctx context.Context) ([]ProxmoxGuest, error)
	GetGuest(ctx context.Context, vmid int) (ProxmoxGuest, error)
	FindByCard(ctx context.Context, cardID string) (ProxmoxGuest, bool, error)
	CreateGuest(ctx context.Context, req CreateWorkerRequest, vmid int) (ProxmoxGuest, error)
	DestroyGuest(ctx context.Context, vmid int) error
	SnapshotVM101(ctx context.Context, label string) error
	RollbackVM101(ctx context.Context, label string, confirm string) error
}

// SSHExecutor runs run-agent forced commands over SSH. Tests use a fake.
type SSHExecutor interface {
	StartRun(ctx context.Context, req StartRunRequest) (RunRecord, error)
	GetRun(ctx context.Context, runID string) (RunRecord, error)
	TailRun(ctx context.Context, runID string, lines int) ([]string, error)
	CancelRun(ctx context.Context, runID string) error
	CollectRun(ctx context.Context, runID string) (CollectResult, error)
}

// Limits come from deployment configuration, never from tool arguments (H7).
type Limits struct {
	MaxWorkers   int
	MaxLarge     int
	VM101MaxRuns int
}

// Config carries deployment configuration. Real values come from env vars
// or a config file; source/docs/tests use documentation values only.
type Config struct {
	PVEBaseURL        string
	PVENode           string
	Pool              string
	Limits            Limits
	SSHHosts          []string
	AllowedHarnesses  []string
	TokenEnvVar       string
	AuditPath         string
	TemplateVMIDLarge int
	TemplateVMIDStd   int
}

// LoadConfig builds Config from a flat env map. Missing required keys fail.
// Only env/config supply real values; defaults are documentation values.
func LoadConfig(env map[string]string) (Config, error) {
	baseURL := strings.TrimSpace(env["HOMELAB_OPS_MCP_PVE_BASE_URL"])
	node := strings.TrimSpace(env["HOMELAB_OPS_MCP_PVE_NODE"])
	hosts := strings.TrimSpace(env["HOMELAB_OPS_MCP_SSH_HOSTS"])
	if baseURL == "" || node == "" || hosts == "" {
		return Config{}, fmt.Errorf("%w: PVE base URL, node and SSH hosts are required", ErrInvalidArguments)
	}
	cfg := Config{
		PVEBaseURL:        baseURL,
		PVENode:           node,
		Pool:              PoolCodexWorkers,
		SSHHosts:          strings.Split(hosts, ","),
		AllowedHarnesses:  []string{string(HarnessCodex), string(HarnessClaudeCode), string(HarnessOpencode)},
		TokenEnvVar:       "HOMELAB_OPS_MCP_PVE_TOKEN",
		TemplateVMIDLarge: 3901,
		TemplateVMIDStd:   3900,
	}
	cfg.Limits = Limits{MaxWorkers: 16, MaxLarge: 2, VM101MaxRuns: 1}
	if raw := strings.TrimSpace(env["HOMELAB_OPS_MCP_MAX_WORKERS"]); raw != "" {
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err != nil || n < 0 {
			return Config{}, fmt.Errorf("%w: bad HOMELAB_OPS_MCP_MAX_WORKERS", ErrInvalidArguments)
		}
		cfg.Limits.MaxWorkers = n
	}
	if raw := strings.TrimSpace(env["HOMELAB_OPS_MCP_MAX_LARGE"]); raw != "" {
		var n int
		if _, err := fmt.Sscanf(raw, "%d", &n); err != nil || n < 0 {
			return Config{}, fmt.Errorf("%w: bad HOMELAB_OPS_MCP_MAX_LARGE", ErrInvalidArguments)
		}
		cfg.Limits.MaxLarge = n
	}
	return cfg, nil
}

// MaxWorkersForTest exposes the configured worker limit for tests.
func (c Config) MaxWorkersForTest() int { return c.Limits.MaxWorkers }

// CreateWorkerRequest carries instance creation arguments.
type CreateWorkerRequest struct {
	Profile        Profile
	CardID         string
	IdempotencyKey string
}

// WorkerView is the bounded reply for one worker. It never carries tokens,
// credentials or prompts.
type WorkerView struct {
	VMID    int          `json:"vmid"`
	Profile Profile      `json:"profile"`
	CardID  string       `json:"card_id"`
	Status  WorkerStatus `json:"status"`
	Created bool         `json:"created"`
}

// DestroyWorkerParams carries destroy arguments.
type DestroyWorkerParams struct {
	VMID           int
	CardID         string
	IdempotencyKey string
}

// RollbackParams carries VM101 rollback arguments. Rollback needs an extra
// explicit confirmation argument.
type RollbackParams struct {
	CardID         string
	IdempotencyKey string
	Confirm        bool
	Confirmation   string
	Snapshot       string
}

// RunRecord is the platform record for one run.
type RunRecord struct {
	RunID   string
	Status  RunStatus
	CardID  string
	Host    string
	Harness Harness
}

// StartRunRequest carries start_run arguments.
type StartRunRequest struct {
	Host           string
	Harness        Harness
	Repo           string
	BaseRef        string
	ObjectiveFile  string
	CardID         string
	IdempotencyKey string
}

// CollectResult is the bounded collect reply.
type CollectResult struct {
	RunID  string    `json:"run_id"`
	Status RunStatus `json:"status"`
}

// idempotencyEntry pins one key to its exact parameters (H3).
type idempotencyEntry struct {
	kind   string
	params string
	vmid   int
	runID  string
}

// Server owns the tool surface and its guardrails.
type Server struct {
	proxmox ProxmoxAPI
	ssh     SSHExecutor
	config  Config
	audit   *AuditLogger
	token   string

	mutex     sync.Mutex
	keys      map[string]idempotencyEntry
	nextVMID  int
	vm101Runs map[string]RunRecord
	lastReply any
}

// NewServer builds a Server. Audit may be nil (then NullAudit is used).
func NewServer(proxmox ProxmoxAPI, ssh SSHExecutor, config Config, audit *AuditLogger) *Server {
	if audit == nil {
		audit = NullAudit()
	}
	if config.Pool == "" {
		config.Pool = PoolCodexWorkers
	}
	return &Server{
		proxmox:   proxmox,
		ssh:       ssh,
		config:    config,
		audit:     audit,
		keys:      make(map[string]idempotencyEntry),
		nextVMID:  DynamicVMIDMin,
		vm101Runs: make(map[string]RunRecord),
	}
}

// SetTokenForTest injects a token value for redaction tests. The token is
// never written to audit lines or replies.
func (s *Server) SetTokenForTest(token string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.token = token
}

// LastReplyForTest returns the most recent bounded reply.
func (s *Server) LastReplyForTest() any {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	return s.lastReply
}

// ExitCodeFor maps an uncertain outcome to process exit code 78 (H4).
func ExitCodeFor(err error) int {
	if errors.Is(err, ErrOutcomeUncertain) {
		return ExitOutcomeUncertain
	}
	return 0
}

// validateVMID rejects anything outside 3000-3899 before any API call (H2).
// VM101, LXC210, templates 3900-3902, 3990 and 4000-4999 are always refused.
func validateVMID(vmid int) error {
	if vmid < DynamicVMIDMin || vmid > DynamicVMIDMax {
		return fmt.Errorf("%w: %d not in %d-%d", ErrVMIDRefused, vmid, DynamicVMIDMin, DynamicVMIDMax)
	}
	return nil
}

// checkIdempotencyKey requires key format <card_id>:<step> (H3).
func checkIdempotencyKey(cardID, key, step string) error {
	if strings.TrimSpace(cardID) == "" || strings.TrimSpace(key) == "" || strings.TrimSpace(step) == "" {
		return fmt.Errorf("%w: card, key and step are required", ErrInvalidArguments)
	}
	parts := strings.Split(key, ":")
	if len(parts) != 2 || parts[0] != cardID || parts[1] != step {
		return fmt.Errorf("%w: idempotency_key must be <card_id>:<step>", ErrInvalidArguments)
	}
	return nil
}

// requireGuardedGuest enforces H2: the guest must be in pool codex-workers
// AND tagged codex-worker AND tagged card-<id>.
func requireGuardedGuest(guest ProxmoxGuest, cardID string) error {
	if guest.Pool != PoolCodexWorkers {
		return fmt.Errorf("%w: pool %q", ErrPoolMismatch, guest.Pool)
	}
	var hasWorker, hasCard bool
	for _, tag := range guest.Tags {
		if tag == TagWorker {
			hasWorker = true
		}
		if tag == CardTagPrefix+cardID {
			hasCard = true
		}
	}
	if !hasWorker || !hasCard {
		return fmt.Errorf("%w: vmid %d", ErrTagMismatch, guest.VMID)
	}
	return nil
}

// isUncertain reports timeout/disconnect/read-back mismatch (H4).
func isUncertain(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, ErrOutcomeUncertain)
}

// toUncertain converts transport failures to outcome_uncertain (H4).
func toUncertain(op string, err error) error {
	if isUncertain(err) {
		return fmt.Errorf("%s: %w", op, ErrOutcomeUncertain)
	}
	return err
}

// CreateWorker creates or returns the existing instance for the card (H3:
// the Proxmox tag is the source of truth).
func (s *Server) CreateWorker(ctx context.Context, req CreateWorkerRequest) (WorkerView, error) {
	start := time.Now()
	result := "ok"
	var card string
	defer func() { s.audit.Log("scheduler", "create_worker", card, result, 0, "", start) }()
	card = req.CardID
	if req.Profile != ProfileStandard && req.Profile != ProfileLarge {
		result = "error"
		return WorkerView{}, fmt.Errorf("%w: profile must be standard|large", ErrInvalidArguments)
	}
	if err := checkIdempotencyKey(req.CardID, req.IdempotencyKey, "create"); err != nil {
		result = "error"
		return WorkerView{}, err
	}
	s.mutex.Lock()
	if entry, ok := s.keys[req.IdempotencyKey]; ok {
		want := string(req.Profile) + "\x00" + req.CardID
		if entry.kind != "create_worker" || entry.params != want {
			s.mutex.Unlock()
			result = "error"
			return WorkerView{}, fmt.Errorf("%w: key %q", ErrIdempotencyConflict, req.IdempotencyKey)
		}
		vmid := entry.vmid
		s.mutex.Unlock()
		// Same key, same params: read back the live platform record (H3).
		// A missing record keeps UNKNOWN unresolved; never recreate here.
		guest, err := s.proxmox.GetGuest(ctx, vmid)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				result = "error"
				return WorkerView{}, fmt.Errorf("%w: prior instance %d is gone; reconcile before retry", ErrUnknownUnresolved, vmid)
			}
			if isUncertain(err) {
				result = "uncertain"
				return WorkerView{}, toUncertain("create_worker", err)
			}
			result = "error"
			return WorkerView{}, err
		}
		view := WorkerView{VMID: guest.VMID, Profile: guest.Profile, CardID: guest.CardID, Status: guest.Status}
		s.setLastReply(view)
		return view, nil
	}
	s.mutex.Unlock()

	// Tag is the source of truth: read back before create.
	existing, found, err := s.proxmox.FindByCard(ctx, req.CardID)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return WorkerView{}, toUncertain("create_worker", err)
		}
		result = "error"
		return WorkerView{}, err
	}
	if found {
		// Same card, different params (e.g. profile) is a conflict (H3).
		if existing.Profile != "" && existing.Profile != req.Profile {
			result = "error"
			return WorkerView{}, fmt.Errorf("%w: card %q already exists with profile %q", ErrIdempotencyConflict, req.CardID, existing.Profile)
		}
		s.mutex.Lock()
		s.keys[req.IdempotencyKey] = idempotencyEntry{kind: "create_worker", params: string(req.Profile) + "\x00" + req.CardID, vmid: existing.VMID}
		s.mutex.Unlock()
		view := WorkerView{VMID: existing.VMID, Profile: existing.Profile, CardID: existing.CardID, Status: existing.Status}
		s.setLastReply(view)
		return view, nil
	}

	// Limits from deployment configuration (H7).
	workers, err := s.proxmox.ListWorkers(ctx)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return WorkerView{}, toUncertain("create_worker", err)
		}
		result = "error"
		return WorkerView{}, err
	}
	large := 0
	for _, w := range workers {
		if w.Profile == ProfileLarge {
			large++
		}
	}
	if len(workers) >= s.config.Limits.MaxWorkers {
		result = "error"
		return WorkerView{}, fmt.Errorf("%w: workers %d >= max %d", ErrLimitExceeded, len(workers), s.config.Limits.MaxWorkers)
	}
	if req.Profile == ProfileLarge && large >= s.config.Limits.MaxLarge {
		result = "error"
		return WorkerView{}, fmt.Errorf("%w: large workers %d >= max %d", ErrLimitExceeded, large, s.config.Limits.MaxLarge)
	}

	vmid, err := s.allocateVMID(workers)
	if err != nil {
		result = "error"
		return WorkerView{}, err
	}
	guest, err := s.proxmox.CreateGuest(ctx, req, vmid)
	if err != nil {
		if isUncertain(err) {
			// H4: no retry here. The caller must reconcile, which reads the tag.
			result = "uncertain"
			return WorkerView{}, toUncertain("create_worker", err)
		}
		result = "error"
		return WorkerView{}, err
	}
	s.mutex.Lock()
	s.keys[req.IdempotencyKey] = idempotencyEntry{kind: "create_worker", params: string(req.Profile) + "\x00" + req.CardID, vmid: guest.VMID}
	s.mutex.Unlock()
	view := WorkerView{VMID: guest.VMID, Profile: req.Profile, CardID: req.CardID, Status: guest.Status, Created: true}
	s.setLastReply(view)
	return view, nil
}

func (s *Server) allocateVMID(workers []ProxmoxGuest) (int, error) {
	used := make(map[int]bool, len(workers))
	for _, w := range workers {
		used[w.VMID] = true
	}
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for vmid := s.nextVMID; vmid <= DynamicVMIDMax; vmid++ {
		if !used[vmid] {
			s.nextVMID = vmid + 1
			return vmid, nil
		}
	}
	for vmid := DynamicVMIDMin; vmid < s.nextVMID; vmid++ {
		if !used[vmid] {
			s.nextVMID = vmid + 1
			return vmid, nil
		}
	}
	return 0, fmt.Errorf("%w: no free VMID in %d-%d", ErrLimitExceeded, DynamicVMIDMin, DynamicVMIDMax)
}

// ListWorkers lists worker instances (read-only).
func (s *Server) ListWorkers(ctx context.Context) ([]WorkerView, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "list_workers", "", result, 0, "", start) }()
	workers, err := s.proxmox.ListWorkers(ctx)
	if err != nil {
		result = "error"
		return nil, err
	}
	out := make([]WorkerView, 0, len(workers))
	for _, w := range workers {
		out = append(out, WorkerView{VMID: w.VMID, Profile: w.Profile, CardID: w.CardID, Status: w.Status})
	}
	s.setLastReply(out)
	return out, nil
}

// GetWorker reads one worker. Protected VMIDs are refused before any call.
func (s *Server) GetWorker(ctx context.Context, vmid int) (WorkerView, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "get_worker", "", result, vmid, "", start) }()
	if err := validateVMID(vmid); err != nil {
		result = "error"
		return WorkerView{}, err
	}
	guest, err := s.proxmox.GetGuest(ctx, vmid)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return WorkerView{}, toUncertain("get_worker", err)
		}
		result = "error"
		return WorkerView{}, err
	}
	view := WorkerView{VMID: guest.VMID, Profile: guest.Profile, CardID: guest.CardID, Status: guest.Status}
	s.setLastReply(view)
	return view, nil
}

// DestroyWorker destroys a guarded worker (H2). Destructive.
func (s *Server) DestroyWorker(ctx context.Context, params DestroyWorkerParams) error {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "destroy_worker", params.CardID, result, params.VMID, "", start) }()
	if err := validateVMID(params.VMID); err != nil {
		result = "error"
		return err
	}
	if err := checkIdempotencyKey(params.CardID, params.IdempotencyKey, "destroy"); err != nil {
		result = "error"
		return err
	}
	guest, err := s.proxmox.GetGuest(ctx, params.VMID)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return toUncertain("destroy_worker", err)
		}
		result = "error"
		return err
	}
	if err := requireGuardedGuest(guest, params.CardID); err != nil {
		result = "error"
		return err
	}
	if err := s.proxmox.DestroyGuest(ctx, params.VMID); err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return toUncertain("destroy_worker", err)
		}
		result = "error"
		return err
	}
	s.setLastReply(map[string]any{"vmid": params.VMID, "destroyed": true})
	return nil
}

// ReconcileWorker settles an uncertain instance operation by reading the
// Proxmox tag, never by repeating the operation (H4).
func (s *Server) ReconcileWorker(ctx context.Context, vmid int, cardID string) (WorkerView, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "reconcile_worker", cardID, result, vmid, "", start) }()
	if err := validateVMID(vmid); err != nil {
		result = "error"
		return WorkerView{}, err
	}
	guest, err := s.proxmox.GetGuest(ctx, vmid)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			result = "error"
			return WorkerView{}, err
		}
		if isUncertain(err) {
			result = "uncertain"
			return WorkerView{}, toUncertain("reconcile_worker", err)
		}
		result = "error"
		return WorkerView{}, err
	}
	view := WorkerView{VMID: guest.VMID, Profile: guest.Profile, CardID: guest.CardID, Status: guest.Status}
	s.setLastReply(view)
	return view, nil
}

// ReconcileCreate settles an uncertain create by reading the Proxmox tag for
// the card, never by repeating the clone (H4).
func (s *Server) ReconcileCreate(ctx context.Context, cardID string) (WorkerView, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "reconcile_worker", cardID, result, 0, "", start) }()
	if strings.TrimSpace(cardID) == "" {
		result = "error"
		return WorkerView{}, fmt.Errorf("%w: card id is required", ErrInvalidArguments)
	}
	guest, found, err := s.proxmox.FindByCard(ctx, cardID)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return WorkerView{}, toUncertain("reconcile_worker", err)
		}
		result = "error"
		return WorkerView{}, err
	}
	if !found {
		result = "error"
		return WorkerView{}, fmt.Errorf("%w: no instance tagged for card %q", ErrNotFound, cardID)
	}
	view := WorkerView{VMID: guest.VMID, Profile: guest.Profile, CardID: guest.CardID, Status: guest.Status}
	s.setLastReply(view)
	return view, nil
}

// SnapshotVM101 snapshots VM101.
func (s *Server) SnapshotVM101(ctx context.Context, cardID, key, label string) error {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "snapshot_vm101", cardID, result, 0, "", start) }()
	if err := checkIdempotencyKey(cardID, key, "snapshot"); err != nil {
		result = "error"
		return err
	}
	if err := s.proxmox.SnapshotVM101(ctx, label); err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return toUncertain("snapshot_vm101", err)
		}
		result = "error"
		return err
	}
	s.setLastReply(map[string]any{"snapshot": label})
	return nil
}

// RollbackVM101 rolls VM101 back. It needs an extra explicit confirmation
// argument; without it the call is refused. Destructive.
func (s *Server) RollbackVM101(ctx context.Context, params RollbackParams) error {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "rollback_vm101", params.CardID, result, 0, "", start) }()
	if err := checkIdempotencyKey(params.CardID, params.IdempotencyKey, "rollback"); err != nil {
		result = "error"
		return err
	}
	if !params.Confirm || params.Confirmation != "rollback-vm101:"+params.CardID {
		result = "error"
		return fmt.Errorf("%w: rollback_vm101 needs explicit confirmation", ErrInvalidArguments)
	}
	if err := s.proxmox.RollbackVM101(ctx, params.Snapshot, params.Confirmation); err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return toUncertain("rollback_vm101", err)
		}
		result = "error"
		return err
	}
	s.setLastReply(map[string]any{"rollback": params.Snapshot})
	return nil
}

// StartRun starts a run through SSH to the forced command (H7: VM101 one
// run at a time; limits from config).
func (s *Server) StartRun(ctx context.Context, req StartRunRequest) (RunRecord, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "start_run", req.CardID, result, 0, "", start) }()
	if err := checkIdempotencyKey(req.CardID, req.IdempotencyKey, "start"); err != nil {
		result = "error"
		return RunRecord{}, err
	}
	if !validHarness(req.Harness, s.config.AllowedHarnesses) {
		result = "error"
		return RunRecord{}, fmt.Errorf("%w: harness must be codex|claude-code|opencode", ErrInvalidArguments)
	}
	if strings.TrimSpace(req.Host) == "" || strings.TrimSpace(req.Repo) == "" || strings.TrimSpace(req.BaseRef) == "" || strings.TrimSpace(req.ObjectiveFile) == "" {
		result = "error"
		return RunRecord{}, fmt.Errorf("%w: host, repo, base_ref and objective_file are required", ErrInvalidArguments)
	}
	s.mutex.Lock()
	if entry, ok := s.keys[req.IdempotencyKey]; ok {
		if entry.kind == "start_run" && entry.params == startRunParams(req) {
			runID := entry.runID
			s.mutex.Unlock()
			rec, err := s.ssh.GetRun(ctx, runID)
			if err != nil {
				result = "error"
				return RunRecord{}, err
			}
			s.setLastReply(boundedRun(rec))
			return rec, nil
		}
		s.mutex.Unlock()
		result = "error"
		return RunRecord{}, fmt.Errorf("%w: key %q", ErrIdempotencyConflict, req.IdempotencyKey)
	}
	// VM101 admits one run at a time (deployment-configured limit).
	if isVM101Host(req.Host) {
		for _, rec := range s.vm101Runs {
			if rec.Status == RunStatusRunning {
				s.mutex.Unlock()
				result = "error"
				return RunRecord{}, fmt.Errorf("%w: vm101 already runs %s", ErrLimitExceeded, rec.RunID)
			}
		}
	}
	s.mutex.Unlock()
	rec, err := s.ssh.StartRun(ctx, req)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return RunRecord{}, toUncertain("start_run", err)
		}
		result = "error"
		return RunRecord{}, err
	}
	s.mutex.Lock()
	s.keys[req.IdempotencyKey] = idempotencyEntry{kind: "start_run", params: startRunParams(req), runID: rec.RunID}
	if isVM101Host(req.Host) {
		s.vm101Runs[rec.RunID] = rec
	}
	s.mutex.Unlock()
	s.setLastReply(boundedRun(rec))
	return rec, nil
}

func startRunParams(req StartRunRequest) string {
	return strings.Join([]string{req.Host, string(req.Harness), req.Repo, req.BaseRef, req.ObjectiveFile, req.CardID}, "\x00")
}

func validHarness(h Harness, allowed []string) bool {
	if len(allowed) == 0 {
		return h == HarnessCodex || h == HarnessClaudeCode || h == HarnessOpencode
	}
	for _, a := range allowed {
		if string(h) == a {
			return true
		}
	}
	return false
}

func isVM101Host(host string) bool {
	trimmed := strings.TrimSpace(strings.ToLower(host))
	return trimmed == "vm101" || trimmed == "vm-101"
}

// GetRun reads one run record.
func (s *Server) GetRun(ctx context.Context, runID string) (RunRecord, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "get_run", "", result, 0, runID, start) }()
	if strings.TrimSpace(runID) == "" {
		result = "error"
		return RunRecord{}, fmt.Errorf("%w: run id is required", ErrInvalidArguments)
	}
	rec, err := s.ssh.GetRun(ctx, runID)
	if err != nil {
		result = "error"
		return RunRecord{}, err
	}
	if _, err := ParseRunStatus(string(rec.Status)); err != nil {
		result = "error"
		return RunRecord{}, err
	}
	s.setLastReply(boundedRun(rec))
	return rec, nil
}

// TailRun tails run output.
func (s *Server) TailRun(ctx context.Context, runID string, lines int) ([]string, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "tail_run", "", result, 0, runID, start) }()
	if strings.TrimSpace(runID) == "" {
		result = "error"
		return nil, fmt.Errorf("%w: run id is required", ErrInvalidArguments)
	}
	out, err := s.ssh.TailRun(ctx, runID, lines)
	if err != nil {
		result = "error"
		return nil, err
	}
	if len(out) > 200 {
		out = out[len(out)-200:]
	}
	s.setLastReply(map[string]any{"run_id": runID, "lines": len(out)})
	return out, nil
}

// CancelRun cancels a run. Destructive.
func (s *Server) CancelRun(ctx context.Context, runID, cardID, key string) error {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "cancel_run", cardID, result, 0, runID, start) }()
	if strings.TrimSpace(runID) == "" {
		result = "error"
		return fmt.Errorf("%w: run id is required", ErrInvalidArguments)
	}
	if err := checkIdempotencyKey(cardID, key, "cancel"); err != nil {
		result = "error"
		return err
	}
	if err := s.ssh.CancelRun(ctx, runID); err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return toUncertain("cancel_run", err)
		}
		result = "error"
		return err
	}
	s.mutex.Lock()
	delete(s.vm101Runs, runID)
	s.mutex.Unlock()
	s.setLastReply(map[string]any{"run_id": runID, "canceled": true})
	return nil
}

// CollectRun collects a finished run.
func (s *Server) CollectRun(ctx context.Context, runID string) (CollectResult, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "collect_run", "", result, 0, runID, start) }()
	if strings.TrimSpace(runID) == "" {
		result = "error"
		return CollectResult{}, fmt.Errorf("%w: run id is required", ErrInvalidArguments)
	}
	collected, err := s.ssh.CollectRun(ctx, runID)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return CollectResult{}, toUncertain("collect_run", err)
		}
		result = "error"
		return CollectResult{}, err
	}
	if _, err := ParseRunStatus(string(collected.Status)); err != nil {
		// Malformed/unproven replies never settle an operation.
		result = "error"
		return CollectResult{}, err
	}
	s.mutex.Lock()
	delete(s.vm101Runs, runID)
	s.mutex.Unlock()
	s.setLastReply(collected)
	return collected, nil
}

// ReconcileRun settles an uncertain run by reading the run record, never by
// re-executing (H4). A malformed reply keeps the record untouched.
func (s *Server) ReconcileRun(ctx context.Context, runID string) (RunRecord, error) {
	start := time.Now()
	result := "ok"
	defer func() { s.audit.Log("scheduler", "reconcile_run", "", result, 0, runID, start) }()
	if strings.TrimSpace(runID) == "" {
		result = "error"
		return RunRecord{}, fmt.Errorf("%w: run id is required", ErrInvalidArguments)
	}
	rec, err := s.ssh.GetRun(ctx, runID)
	if err != nil {
		if isUncertain(err) {
			result = "uncertain"
			return RunRecord{}, toUncertain("reconcile_run", err)
		}
		result = "error"
		return RunRecord{}, err
	}
	if _, err := ParseRunStatus(string(rec.Status)); err != nil {
		result = "error"
		return RunRecord{}, fmt.Errorf("reconcile_run keeps unproven status: %w", err)
	}
	s.setLastReply(boundedRun(rec))
	return rec, nil
}

func boundedRun(rec RunRecord) map[string]any {
	return map[string]any{"run_id": rec.RunID, "status": string(rec.Status), "card_id": rec.CardID, "host": rec.Host, "harness": string(rec.Harness)}
}

func (s *Server) setLastReply(value any) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.lastReply = value
}

// callInt extracts an integer argument.
func callInt(args map[string]any, key string) (int, error) {
	raw, ok := args[key]
	if !ok {
		return 0, fmt.Errorf("%w: %s is required", ErrInvalidArguments, key)
	}
	switch value := raw.(type) {
	case float64:
		return int(value), nil
	case int:
		return value, nil
	case json.Number:
		parsed, err := value.Int64()
		if err != nil {
			return 0, fmt.Errorf("%w: %s must be an integer", ErrInvalidArguments, key)
		}
		return int(parsed), nil
	default:
		return 0, fmt.Errorf("%w: %s must be an integer", ErrInvalidArguments, key)
	}
}

// callString extracts a string argument.
func callString(args map[string]any, key string, required bool) (string, error) {
	raw, ok := args[key]
	if !ok {
		if required {
			return "", fmt.Errorf("%w: %s is required", ErrInvalidArguments, key)
		}
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%w: %s must be a string", ErrInvalidArguments, key)
	}
	if required && strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%w: %s is required", ErrInvalidArguments, key)
	}
	return value, nil
}

// callBool extracts a boolean argument.
func callBool(args map[string]any, key string) (bool, error) {
	raw, ok := args[key]
	if !ok {
		return false, nil
	}
	value, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("%w: %s must be a boolean", ErrInvalidArguments, key)
	}
	return value, nil
}

// CallTool dispatches one stdio MCP tool call to the guardrailed server
// methods. Unknown names are errors; replies are bounded and never carry
// tokens, credentials or prompts.
func (s *Server) CallTool(ctx context.Context, name string, arguments json.RawMessage) (any, error) {
	args := map[string]any{}
	if len(bytesTrimSpaceJSON(arguments)) != 0 && string(bytesTrimSpaceJSON(arguments)) != "null" {
		decoder := json.NewDecoder(strings.NewReader(string(arguments)))
		decoder.UseNumber()
		if err := decoder.Decode(&args); err != nil {
			return nil, fmt.Errorf("%w: arguments must be one JSON object", ErrInvalidArguments)
		}
		var extra struct{}
		if err := decoder.Decode(&extra); err == nil {
			return nil, fmt.Errorf("%w: arguments must be one JSON object", ErrInvalidArguments)
		}
	}
	switch name {
	case "create_worker":
		profile, err := callString(args, "profile", true)
		if err != nil {
			return nil, err
		}
		cardID, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		return s.CreateWorker(ctx, CreateWorkerRequest{Profile: Profile(profile), CardID: cardID, IdempotencyKey: key})
	case "list_workers":
		return s.ListWorkers(ctx)
	case "get_worker":
		vmid, err := callInt(args, "vmid")
		if err != nil {
			return nil, err
		}
		return s.GetWorker(ctx, vmid)
	case "destroy_worker":
		vmid, err := callInt(args, "vmid")
		if err != nil {
			return nil, err
		}
		cardID, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		if err := s.DestroyWorker(ctx, DestroyWorkerParams{VMID: vmid, CardID: cardID, IdempotencyKey: key}); err != nil {
			return nil, err
		}
		return map[string]any{"vmid": vmid, "destroyed": true}, nil
	case "reconcile_worker":
		vmid, err := callInt(args, "vmid")
		if err != nil {
			return nil, err
		}
		cardID, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		return s.ReconcileWorker(ctx, vmid, cardID)
	case "snapshot_vm101":
		cardID, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		label, err := callString(args, "label", true)
		if err != nil {
			return nil, err
		}
		if err := s.SnapshotVM101(ctx, cardID, key, label); err != nil {
			return nil, err
		}
		return map[string]any{"snapshot": label}, nil
	case "rollback_vm101":
		cardID, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		snapshot, err := callString(args, "snapshot", true)
		if err != nil {
			return nil, err
		}
		confirm, err := callBool(args, "confirm")
		if err != nil {
			return nil, err
		}
		confirmation, err := callString(args, "confirmation", false)
		if err != nil {
			return nil, err
		}
		if err := s.RollbackVM101(ctx, RollbackParams{CardID: cardID, IdempotencyKey: key, Snapshot: snapshot, Confirm: confirm, Confirmation: confirmation}); err != nil {
			return nil, err
		}
		return map[string]any{"rollback": snapshot}, nil
	case "start_run":
		host, err := callString(args, "host", true)
		if err != nil {
			return nil, err
		}
		harness, err := callString(args, "harness", true)
		if err != nil {
			return nil, err
		}
		repo, err := callString(args, "repo", true)
		if err != nil {
			return nil, err
		}
		baseRef, err := callString(args, "base_ref", true)
		if err != nil {
			return nil, err
		}
		objectiveFile, err := callString(args, "objective_file", true)
		if err != nil {
			return nil, err
		}
		cardID, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		rec, err := s.StartRun(ctx, StartRunRequest{Host: host, Harness: Harness(harness), Repo: repo, BaseRef: baseRef, ObjectiveFile: objectiveFile, CardID: cardID, IdempotencyKey: key})
		if err != nil {
			return nil, err
		}
		return boundedRun(rec), nil
	case "get_run":
		runID, err := callString(args, "run_id", true)
		if err != nil {
			return nil, err
		}
		rec, err := s.GetRun(ctx, runID)
		if err != nil {
			return nil, err
		}
		return boundedRun(rec), nil
	case "tail_run":
		runID, err := callString(args, "run_id", true)
		if err != nil {
			return nil, err
		}
		lines := 50
		if raw, ok := args["lines"]; ok {
			switch value := raw.(type) {
			case float64:
				lines = int(value)
			case int:
				lines = value
			case json.Number:
				parsed, err := value.Int64()
				if err != nil {
					return nil, fmt.Errorf("%w: lines must be an integer", ErrInvalidArguments)
				}
				lines = int(parsed)
			default:
				return nil, fmt.Errorf("%w: lines must be an integer", ErrInvalidArguments)
			}
		}
		out, err := s.TailRun(ctx, runID, lines)
		if err != nil {
			return nil, err
		}
		return map[string]any{"run_id": runID, "lines": out}, nil
	case "cancel_run":
		runID, err := callString(args, "run_id", true)
		if err != nil {
			return nil, err
		}
		cardID, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		if err := s.CancelRun(ctx, runID, cardID, key); err != nil {
			return nil, err
		}
		return map[string]any{"run_id": runID, "canceled": true}, nil
	case "collect_run":
		runID, err := callString(args, "run_id", true)
		if err != nil {
			return nil, err
		}
		return s.CollectRun(ctx, runID)
	case "reconcile_run":
		runID, err := callString(args, "run_id", true)
		if err != nil {
			return nil, err
		}
		rec, err := s.ReconcileRun(ctx, runID)
		if err != nil {
			return nil, err
		}
		return boundedRun(rec), nil
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func bytesTrimSpaceJSON(raw json.RawMessage) json.RawMessage {
	return json.RawMessage(bytes.TrimSpace(raw))
}
