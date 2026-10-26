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
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/runcontract"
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
	ErrUnsupportedRunContract = errors.New("unsupported_run_contract: production start and settlement await custody and cancellation acceptance")
	ErrVMIDRefused            = errors.New("vmid is refused: outside the dynamic worker range")
	ErrPoolMismatch           = errors.New("guest is not in pool codex-workers")
	ErrTagMismatch            = errors.New("guest lacks the required codex-worker/card tags")
	ErrInvalidArguments       = errors.New("invalid tool arguments")
	ErrNotFound               = errors.New("resource not found")
	ErrIdempotencyConflict    = errors.New("idempotency key already used with different parameters")
	ErrOutcomeUncertain       = errors.New("outcome_uncertain")
	ErrLimitExceeded          = errors.New("deployment-configured limit exceeded")
	ErrUnknownUnresolved      = errors.New("unknown outcome must be reconciled before mutation")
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
	IdempotencyKey string
	VMID           int
	Pool           string
	Tags           []string
	Status         WorkerStatus
	CardID         string
	Profile        Profile
	Binding        WorkerBinding
}

// ProxmoxAPI is the narrow Proxmox boundary. Implementations must refuse
// redirects on mutating calls (H4: redirect -> outcome_uncertain).
type ProxmoxAPI interface {
	ListWorkers(ctx context.Context) ([]ProxmoxGuest, error)
	GetGuest(ctx context.Context, vmid int) (ProxmoxGuest, error)
	FindByCard(ctx context.Context, cardID string) (ProxmoxGuest, bool, error)
	CreateGuest(ctx context.Context, req CreateWorkerRequest, vmid int) (ProxmoxGuest, error)
	DestroyGuest(ctx context.Context, vmid int, key string) error
	SnapshotVM101(ctx context.Context, label, key string) (string, error)
	RollbackVM101(ctx context.Context, label, confirm, key string) (string, error)
	ObserveVM101(ctx context.Context, receipt, kind string) (bool, error)
}

// SSHExecutor runs run-agent forced commands over SSH. TailRun transports
// bounded NDJSON StatusEvent records, never trusted worker output. Tests use a fake.
type SSHExecutor interface {
	StartRun(ctx context.Context, req StartRunRequest) (RunRecord, error)
	GetRun(ctx context.Context, runID string) (RunRecord, error)
	TailRun(ctx context.Context, runID string, lines int) ([]string, error)
	CancelRun(ctx context.Context, runID, key string) error
	CollectRun(ctx context.Context, runID, key string) (CollectResult, error)
	FindRun(ctx context.Context, req StartRunRequest) (RunRecord, error)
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
	WorkerHosts       map[int]WorkerHost
	PVERootCAs        *x509.CertPool
	CustodyRoot       string
	sshTrust          sshTrust
	trust             *trustBundle
	RunBudget         runcontract.Budget
	StatePath         string
	ClientGeneration  uint64
	VM101Host         string
	SSHBinary         string
	Token             string
	Secrets           []string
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
	for _, item := range []struct {
		name string
		dst  *int
	}{
		{"HOMELAB_OPS_MCP_MAX_WORKERS", &cfg.Limits.MaxWorkers},
		{"HOMELAB_OPS_MCP_MAX_LARGE", &cfg.Limits.MaxLarge},
		{"HOMELAB_OPS_MCP_VM101_MAX_RUNS", &cfg.Limits.VM101MaxRuns},
	} {
		n, err := strconv.Atoi(env[item.name])
		if err != nil || n < 0 {
			return Config{}, ErrInvalidArguments
		}
		*item.dst = n
	}
	cfg.StatePath = env["HOMELAB_OPS_MCP_STATE_PATH"]
	var budgetErr error
	cfg.RunBudget.RuntimeSeconds, budgetErr = strconv.ParseInt(env["HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS"], 10, 64)
	if budgetErr != nil {
		return Config{}, ErrInvalidArguments
	}
	cfg.RunBudget.FileSizeBytes, budgetErr = strconv.ParseInt(env["HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES"], 10, 64)
	if budgetErr != nil || cfg.RunBudget.Validate() != nil {
		return Config{}, ErrInvalidArguments
	}
	generation := env["HOMELAB_OPS_MCP_CLIENT_GENERATION"]
	clientGeneration, err := strconv.ParseUint(generation, 10, 64)
	if err != nil || clientGeneration == 0 || strconv.FormatUint(clientGeneration, 10) != generation {
		return Config{}, ErrInvalidArguments
	}
	cfg.ClientGeneration = clientGeneration
	cfg.AuditPath = env["HOMELAB_OPS_MCP_AUDIT_PATH"]
	cfg.VM101Host = env["HOMELAB_OPS_MCP_VM101_HOST"]
	cfg.SSHBinary = env["HOMELAB_OPS_MCP_SSH_BINARY"]
	cfg.Token = env[cfg.TokenEnvVar]
	for name, value := range env {
		if credentialName(name) && value != "" {
			cfg.Secrets = append(cfg.Secrets, value)
		}
	}
	if !filepath.IsAbs(cfg.StatePath) || !filepath.IsAbs(cfg.AuditPath) || cfg.VM101Host == "" || cfg.SSHBinary == "" || cfg.Token == "" {
		return Config{}, ErrInvalidArguments
	}
	seenHosts := map[string]bool{}
	for i, host := range cfg.SSHHosts {
		cfg.SSHHosts[i] = strings.TrimSpace(host)
		if !validSSHHost(cfg.SSHHosts[i]) || seenHosts[hostIdentity(cfg.SSHHosts[i])] {
			return Config{}, &ConfigError{"ssh_hosts"}
		}
		seenHosts[hostIdentity(cfg.SSHHosts[i])] = true
	}
	if !contains(cfg.SSHHosts, cfg.VM101Host) {
		return Config{}, ErrInvalidArguments
	}
	if !literalTrustPath(cfg.SSHBinary) {
		return Config{}, &ConfigError{"ssh_binary"}
	}
	parsed, err := url.Parse(cfg.PVEBaseURL)
	// Match tools/provisioning/preflight.py's schema policy:
	// site.network.pve_transport is HTTPS, with no loopback exception.
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || !identifier.MatchString(cfg.PVENode) || cfg.Limits.MaxLarge > cfg.Limits.MaxWorkers || cfg.Limits.VM101MaxRuns > 1 || !filepath.IsAbs(cfg.SSHBinary) {
		return Config{}, ErrInvalidArguments
	}
	if err := loadTrust(&cfg, trustPaths{
		workers:    env["HOMELAB_OPS_MCP_WORKER_HOSTS_FILE"],
		knownHosts: env["HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE"],
		identity:   env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"],
		login:      env["HOMELAB_OPS_MCP_SSH_LOGIN_FILE"],
		ca:         env["HOMELAB_OPS_MCP_PVE_CA_FILE"],
		custody:    env["HOMELAB_OPS_MCP_CUSTODY_ROOT"],
	}); err != nil {
		return Config{}, err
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
	Kind    string       `json:"kind,omitempty"`
	Node    string       `json:"node,omitempty"`
	Host    string       `json:"host,omitempty"`
	HostKey string       `json:"host_key,omitempty"`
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
	ResultCommit string
	RunID        string
	Status       RunStatus
	CardID       string
	Host         string
	Harness      Harness
}

// StartRunRequest carries start_run arguments.
type StartRunRequest struct {
	Budget          runcontract.Budget
	WorkerID        int
	ObjectiveSHA256 string
	Host            string
	Harness         Harness
	Repo            string
	BaseRef         string
	ObjectiveFile   string
	CardID          string
	IdempotencyKey  string
}

// CollectResult is the bounded collect reply.
type CollectResult struct {
	RunID  string    `json:"run_id"`
	Status RunStatus `json:"status"`
}

// Server serializes admission and submissions, including other local processes
// using the same durable journal. An intent remains UNKNOWN until read-back.
type Server struct {
	proxmox        ProxmoxAPI
	ssh            SSHExecutor
	config         Config
	audit          *AuditLogger
	token          string
	mutex          sync.Mutex
	operationMu    sync.Mutex
	operations     map[string]*operation
	lastReply      any
	journal        journal
	lockFile       *os.File
	witness        journalWitness
	writeFailed    bool
	journalFault   func(string) error // test-only crash cut; never configured by clients
	journalDirSync func(string) error // test-only durability model; never configured by clients
}

func NewServer(p ProxmoxAPI, ssh SSHExecutor, cfg Config, audit *AuditLogger) *Server {

	return &Server{proxmox: p, ssh: ssh, config: cfg, audit: audit, token: cfg.Token, operations: map[string]*operation{}}
}
func (s *Server) SetTokenForTest(token string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	s.token = token
}
func (s *Server) LastReplyForTest() any { s.mutex.Lock(); defer s.mutex.Unlock(); return s.lastReply }
func (s *Server) setLastReply(v any)    { s.mutex.Lock(); defer s.mutex.Unlock(); s.lastReply = v }
func ExitCodeFor(err error) int {
	if errors.Is(err, ErrOutcomeUncertain) {
		return 78
	}
	return 0
}
func validateVMID(id int) error {
	if id < DynamicVMIDMin || id > DynamicVMIDMax {
		return ErrVMIDRefused
	}
	return nil
}

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,95}$`)

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
func checkIdempotencyKey(card, key, step string) error {
	_, err := parseStepKey(card, key, step)
	return err
}
func requireGuardedGuest(g ProxmoxGuest, card string) error {
	if g.Pool != PoolCodexWorkers {
		return ErrPoolMismatch
	}
	if !contains(g.Tags, TagWorker) || !contains(g.Tags, CardTagPrefix+card) {
		return ErrTagMismatch
	}
	return nil
}
func validateGuest(g ProxmoxGuest, id int, card string, profile Profile) error {
	if validateVMID(g.VMID) != nil || (id != 0 && g.VMID != id) || !identifier.MatchString(g.CardID) || (card != "" && g.CardID != card) {
		return ErrOutcomeUncertain
	}
	if err := requireGuardedGuest(g, g.CardID); err != nil {
		return err
	}
	if _, err := ParseWorkerStatus(string(g.Status)); err != nil || g.Status == WorkerStatusUnknown {
		return ErrOutcomeUncertain
	}
	if g.Profile != ProfileStandard && g.Profile != ProfileLarge {
		return ErrOutcomeUncertain
	}
	if checkIdempotencyKey(g.CardID, g.IdempotencyKey, "create") != nil {
		return ErrOutcomeUncertain
	}
	if profile != "" && g.Profile != profile {
		return ErrIdempotencyConflict
	}
	return nil
}
func validateRun(r RunRecord, id string, req *StartRunRequest) error {
	if !identifier.MatchString(r.RunID) || !identifier.MatchString(r.CardID) || (id != "" && r.RunID != id) {
		return ErrOutcomeUncertain
	}
	if _, err := ParseRunStatus(string(r.Status)); err != nil || r.Status == RunStatusUnknown {
		return ErrOutcomeUncertain
	}
	if req != nil && (r.RunID != runIdentity(*req) || r.CardID != req.CardID || r.Host != req.Host || r.Harness != req.Harness) {
		return ErrOutcomeUncertain
	}
	return nil
}
func terminal(status RunStatus) bool {
	return status == RunStatusDone || status == RunStatusFailed || status == RunStatusCanceled
}
func workerView(g ProxmoxGuest) WorkerView {
	return WorkerView{VMID: g.VMID, Profile: g.Profile, CardID: g.CardID, Status: g.Status,
		Kind: g.Binding.Kind, Node: g.Binding.Node, Host: g.Binding.Host, HostKey: g.Binding.HostKey}
}
func boundedRun(r RunRecord) map[string]any {
	return map[string]any{"run_id": r.RunID, "status": r.Status, "card_id": r.CardID, "host": r.Host, "harness": r.Harness}
}
func validHarness(h Harness, allowed []string) bool { return contains(allowed, string(h)) }

func (s *Server) CreateWorker(ctx context.Context, r CreateWorkerRequest) (WorkerView, error) {
	if r.Profile != ProfileStandard && r.Profile != ProfileLarge {
		return WorkerView{}, ErrInvalidArguments
	}
	v, err := s.mutate(ctx, "create_worker", r.CardID, r.IdempotencyKey, "create", r, func(ctx context.Context, o *operation) (any, error) {
		o.Profile = r.Profile
		g, found, err := s.proxmox.FindByCard(ctx, r.CardID)
		if err != nil {
			return nil, err
		}
		if found {
			if err = validateGuest(g, 0, r.CardID, r.Profile); err != nil {
				return nil, err
			}
			if g.IdempotencyKey != r.IdempotencyKey {
				return nil, ErrV1Unsupported
			}
			// An occupied slot is never adopted without this journal's original
			// completion receipt (handled by mutate before this callback).
			return nil, ErrOutcomeUncertain
		}
		workers, err := s.proxmox.ListWorkers(ctx)
		if err != nil {
			return nil, err
		}
		used := map[int]bool{}
		large := 0
		total := 0
		for _, g := range workers {
			if err = validateGuest(g, 0, "", ""); err != nil {
				return nil, err
			}
			used[g.VMID] = true
			total++
			if g.Profile == ProfileLarge {
				large++
			}
		}
		for _, prior := range s.operations {
			if prior.Kind == "create_worker" && prior.VMID != 0 && !used[prior.VMID] && (prior.Unknown || !prior.Released) {
				used[prior.VMID] = true
				total++
				if prior.Profile == ProfileLarge {
					large++
				}
			}
		}
		if total >= s.config.Limits.MaxWorkers || (r.Profile == ProfileLarge && large >= s.config.Limits.MaxLarge) {
			return nil, ErrLimitExceeded
		}
		for id := DynamicVMIDMin; id <= DynamicVMIDMax; id++ {
			if _, bound := s.config.WorkerHosts[id]; bound && !used[id] {
				o.VMID = id
				break
			}
		}
		if o.VMID == 0 {
			return nil, ErrLimitExceeded
		}
		binding := s.config.WorkerHosts[o.VMID]
		if !validWorkerHost(binding) || !contains(s.config.SSHHosts, binding.Host) ||
			hostIdentity(binding.Host) == hostIdentity(s.config.VM101Host) {
			return nil, ErrInvalidArguments
		}
		// Refuse before persisting intent, including after worker deletion or
		// reassignment of the same destination to a different configured VMID.
		for _, prior := range s.operations {
			if prior.Start != nil && hostIdentity(prior.Start.Host) == hostIdentity(binding.Host) {
				return nil, ErrV1Unsupported
			}
		}
		o.Profile = r.Profile
		if lifecycle, ok := s.proxmox.(workerLifecycle); ok {
			o.Creation, err = lifecycle.planCreate(ctx, r, o.VMID)
			if err != nil {
				return nil, err
			}
			if o.Creation == nil || validateCreation(o.Creation) != nil || o.Creation.VMID != o.VMID || o.Creation.Request != r ||
				(WorkerHost{o.Creation.Binding.Host, o.Creation.Binding.HostKey}) != binding {
				return nil, ErrInvalidArguments
			}
		}
		if err = s.submit(o); err != nil {
			return nil, err
		}
		if o.Creation != nil {
			return s.advanceCreation(ctx, o)
		}
		g, err = s.proxmox.CreateGuest(ctx, r, o.VMID)
		if err != nil {
			return nil, ErrOutcomeUncertain
		}
		if err = validateGuest(g, o.VMID, r.CardID, r.Profile); err != nil || g.IdempotencyKey != r.IdempotencyKey || g.Status != WorkerStatusRunning {
			return nil, ErrOutcomeUncertain
		}
		return workerView(g), nil
	})
	if err != nil {
		return WorkerView{}, err
	}
	return v.(WorkerView), nil
}
func (s *Server) ListWorkers(ctx context.Context) ([]WorkerView, error) {
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	gs, err := s.proxmox.ListWorkers(ctx)
	if err != nil {
		return nil, err
	}
	out := []WorkerView{}
	for _, g := range gs {
		if err = validateGuest(g, 0, "", ""); err != nil {
			return nil, err
		}
		out = append(out, workerView(g))
	}
	return out, nil
}
func (s *Server) GetWorker(ctx context.Context, id int) (WorkerView, error) {
	if err := validateVMID(id); err != nil {
		return WorkerView{}, err
	}
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return WorkerView{}, err
	}
	defer unlock()
	g, err := s.proxmox.GetGuest(ctx, id)
	if err != nil {
		return WorkerView{}, err
	}
	if err = validateGuest(g, id, "", ""); err != nil {
		return WorkerView{}, err
	}
	return workerView(g), nil
}
func (s *Server) DestroyWorker(ctx context.Context, r DestroyWorkerParams) error {
	if err := validateVMID(r.VMID); err != nil {
		return err
	}
	_, err := s.mutate(ctx, "destroy_worker", r.CardID, r.IdempotencyKey, "destroy", r, func(ctx context.Context, o *operation) (any, error) {
		for _, prior := range s.operations {
			if prior.Unknown && (prior.Card == r.CardID && prior.Attempt == o.Attempt || prior.VMID == r.VMID || prior.Start != nil && prior.Start.WorkerID == r.VMID) {
				return nil, ErrOutcomeUncertain
			}
		}
		g, err := s.proxmox.GetGuest(ctx, r.VMID)
		if err != nil {
			return nil, err
		}
		if err = validateGuest(g, r.VMID, r.CardID, ""); err != nil {
			return nil, err
		}
		if g.IdempotencyKey != stepKey(r.CardID, o.Attempt, "create") {
			return nil, ErrV1Unsupported
		}
		create := s.operations[stepKey(r.CardID, o.Attempt, "create")]
		if _, staged := s.proxmox.(workerLifecycle); staged && (create == nil || create.Creation == nil) {
			return nil, ErrOutcomeUncertain
		}
		if create != nil && create.Creation != nil {
			if create.Unknown || create.Worker == nil || !creationMatchesGuest(create.Creation, g) {
				return nil, ErrOutcomeUncertain
			}
		}
		for _, prior := range s.operations {
			if prior.Kind == "start_run" && prior.Start != nil && (prior.Start.WorkerID == r.VMID || (g.Binding.Host != "" && prior.Start.Host == g.Binding.Host)) && !s.attemptSettled(ctx, prior) {
				return nil, ErrAttemptUnsettled
			}
		}
		if start := s.operations[stepKey(r.CardID, o.Attempt, "start")]; start == nil || start.Start == nil || start.Start.WorkerID != r.VMID || !s.attemptSettled(ctx, start) {
			return nil, ErrAttemptUnsettled
		}
		o.VMID = r.VMID
		if create != nil && create.Creation != nil {
			o.Destruction = &workerDestruction{Request: r, CreateKey: create.Key,
				Template: create.Creation.Template, Binding: create.Creation.Binding}
		}
		if err = s.submit(o); err != nil {
			return nil, err
		}
		if _, ok := s.proxmox.(destroyObserver); !ok {
			return nil, ErrOutcomeUncertain
		}
		ctx = context.WithValue(ctx, destroyReceiptContext{}, func(receipt string) error {
			if o.Receipt != "" || receipt == "" || len(receipt) > 512 || s.hasToken(receipt) {
				return ErrOutcomeUncertain
			}
			o.Receipt = receipt
			return s.save()
		})
		ctx, cancel := s.destructionContext(ctx, o)
		defer cancel()
		if err = s.proxmox.DestroyGuest(ctx, r.VMID, r.IdempotencyKey); err != nil {
			return nil, ErrOutcomeUncertain
		}
		return s.observe(ctx, o)
	})
	return err
}
func (s *Server) SnapshotVM101(ctx context.Context, card, key, label string) error {
	if !identifier.MatchString(label) {
		return ErrInvalidArguments
	}
	_, err := s.mutate(ctx, "snapshot_vm101", card, key, "snapshot", map[string]string{"label": label}, func(ctx context.Context, o *operation) (any, error) {
		o.VMID = 101
		if err := s.submit(o); err != nil {
			return nil, err
		}
		receipt, err := s.proxmox.SnapshotVM101(ctx, label, key)
		o.Receipt = receipt
		if err != nil {
			return nil, ErrOutcomeUncertain
		}
		if err = s.save(); err != nil {
			return nil, ErrOutcomeUncertain
		}
		return s.observe(ctx, o)
	})
	return err
}
func (s *Server) RollbackVM101(ctx context.Context, r RollbackParams) error {
	if !r.Confirm || r.Confirmation != "rollback-vm101:"+r.CardID || !identifier.MatchString(r.Snapshot) {
		return ErrInvalidArguments
	}
	_, err := s.mutate(ctx, "rollback_vm101", r.CardID, r.IdempotencyKey, "rollback", r, func(ctx context.Context, o *operation) (any, error) {
		o.VMID = 101
		if err := s.submit(o); err != nil {
			return nil, err
		}
		receipt, err := s.proxmox.RollbackVM101(ctx, r.Snapshot, r.Confirmation, r.IdempotencyKey)
		o.Receipt = receipt
		if err != nil {
			return nil, ErrOutcomeUncertain
		}
		if err = s.save(); err != nil {
			return nil, ErrOutcomeUncertain
		}
		return s.observe(ctx, o)
	})
	return err
}
func (s *Server) StartRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	if r.Host == s.config.VM101Host || r.WorkerID == 101 {
		return RunRecord{}, ErrUnsupportedRunContract
	}
	if s.config.RunBudget.Validate() != nil || (r.Budget != (runcontract.Budget{}) && r.Budget != s.config.RunBudget) {
		return RunRecord{}, ErrInvalidArguments
	}
	r.Budget = s.config.RunBudget
	if !contains(s.config.SSHHosts, r.Host) || !validHarness(r.Harness, s.config.AllowedHarnesses) || r.Repo == "" || r.BaseRef == "" || r.ObjectiveFile == "" {
		return RunRecord{}, ErrInvalidArguments
	}
	if validator, ok := s.observations().(interface{ ValidateStart(StartRunRequest) error }); ok {
		if err := validator.ValidateStart(r); err != nil {
			return RunRecord{}, err
		}
	}
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return RunRecord{}, err
	}
	defer unlock()
	ctx = journalContext{ctx, s, s.lockFile}
	if s.operations[r.IdempotencyKey] == nil {
		attempt, err := parseStepKey(r.CardID, r.IdempotencyKey, "start")
		if err != nil {
			return RunRecord{}, err
		}
		if err := s.validateStartWorker(ctx, r, attempt); err != nil {
			return RunRecord{}, err
		}
	}
	v, err := s.mutate(ctx, "start_run", r.CardID, r.IdempotencyKey, "start", r, func(ctx context.Context, o *operation) (any, error) {
		if err := s.admitHost(r); err != nil {
			return nil, err
		}
		o.Start = &r
		if r.Host == s.config.VM101Host {
			count := 0
			for _, prior := range s.operations {
				if prior.Kind == "start_run" && prior.Start != nil && prior.Start.Host == r.Host && !prior.Released {
					count++
				}
			}
			if count >= s.config.Limits.VM101MaxRuns {
				return nil, ErrLimitExceeded
			}
		}
		if err := s.submit(o); err != nil {
			return nil, err
		}
		var rec RunRecord
		var err error
		if production, ok := s.ssh.(*ForcedSSH); ok {
			rec, err = production.startRun(ctx, s, o, r)
		} else {
			rec, err = s.ssh.StartRun(ctx, r)
		}
		if err != nil {
			return nil, ErrOutcomeUncertain
		}
		if err = validateRun(rec, "", &r); err != nil {
			return nil, ErrOutcomeUncertain
		}
		o.RunID = rec.RunID
		if terminal(rec.Status) {
			if err := s.recordTerminal(ctx, o, rec); err != nil {
				return nil, err
			}
		}
		return rec, nil
	})
	if err != nil {
		return RunRecord{}, err
	}
	return v.(RunRecord), nil
}

// validateStartWorker runs under the shared journal lock, before new start
// admission can record settlement or intent. Historical start replies continue
// to use their immutable W6 receipts, even after worker removal.
func (s *Server) validateStartWorker(ctx context.Context, r StartRunRequest, attempt int) error {
	create := s.operations[stepKey(r.CardID, attempt, "create")]
	if create == nil || create.Kind != "create_worker" || create.Card != r.CardID || create.Attempt != attempt ||
		create.Unknown || create.Released || create.Worker == nil || create.Creation == nil ||
		create.VMID != r.WorkerID || validateCreation(create.Creation) != nil {
		return ErrOutcomeUncertain
	}
	if _, err := completionReply(create, s.operations); err != nil {
		return ErrOutcomeUncertain
	}
	binding, bound := s.config.WorkerHosts[r.WorkerID]
	if !bound || !validWorkerHost(binding) || binding.Host != r.Host ||
		binding != (WorkerHost{create.Creation.Binding.Host, create.Creation.Binding.HostKey}) {
		return ErrOutcomeUncertain
	}
	guest, err := s.proxmox.GetGuest(ctx, r.WorkerID)
	if err != nil || validateGuest(guest, r.WorkerID, r.CardID, create.Profile) != nil ||
		!creationMatchesGuest(create.Creation, guest) || guest.Status != WorkerStatusRunning {
		return ErrOutcomeUncertain
	}
	return nil
}

func (s *Server) GetRun(ctx context.Context, id string) (RunRecord, error) {
	if !identifier.MatchString(id) {
		return RunRecord{}, ErrInvalidArguments
	}
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return RunRecord{}, err
	}
	defer unlock()
	return s.getRun(ctx, id)
}

// getRun is used by mutations that already hold the admission lock.
func (s *Server) getRun(ctx context.Context, id string) (RunRecord, error) {
	if !identifier.MatchString(id) {
		return RunRecord{}, ErrInvalidArguments
	}
	r, err := s.observations().GetRun(ctx, id)
	if err != nil {
		return RunRecord{}, err
	}
	if !contains(s.config.SSHHosts, r.Host) || !validHarness(r.Harness, s.config.AllowedHarnesses) {
		return RunRecord{}, ErrOutcomeUncertain
	}
	if err = validateRun(r, id, nil); err != nil {
		return RunRecord{}, err
	}
	return r, nil
}
func (s *Server) TailRun(ctx context.Context, id string, lines int) (TailResult, error) {
	result := TailResult{RunID: id, Events: []StatusEvent{}}
	if !identifier.MatchString(id) || lines < 1 {
		return TailResult{}, ErrInvalidArguments
	}
	if lines > 200 {
		lines = 200
	}
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return TailResult{}, err
	}
	defer unlock()
	records, err := s.observations().TailRun(ctx, id, lines)
	if err != nil {
		return TailResult{}, err
	}
	total := 0
	for _, record := range records {
		total += len(record)
		if total > 65536 {
			return TailResult{}, ErrOutcomeUncertain
		}
		if event, ok := decodeStatusEvent(record, id); ok {
			result.Events = append(result.Events, event)
			result.Truncated = result.Truncated || event.Truncated || event.WindowTruncated
		}
	}
	if len(result.Events) > lines {
		result.Events = result.Events[len(result.Events)-lines:]
		result.Truncated = true
	}
	result.EventCount = len(result.Events)
	return result, nil
}
func (s *Server) CancelRun(ctx context.Context, id, card, key string) error {
	if _, ok := s.observations().(cancellationObserver); !ok {
		return ErrUnsupportedRunContract
	}
	_, err := s.mutate(ctx, "cancel_run", card, key, "cancel", map[string]string{"run_id": id}, func(ctx context.Context, o *operation) (any, error) {
		r, err := s.getRun(ctx, id)
		if err != nil {
			return nil, err
		}
		if r.CardID != card || s.validateRunStep(r, card, key, "cancel") != nil {
			return nil, ErrInvalidArguments
		}
		o.RunID = id
		if err = s.submit(o); err != nil {
			return nil, err
		}
		if production, ok := s.ssh.(*ForcedSSH); ok {
			err = production.cancelRun(ctx, s, o)
		} else {
			err = s.ssh.CancelRun(ctx, id, key)
		}
		if err != nil {
			return nil, ErrOutcomeUncertain
		}
		return s.observe(ctx, o)
	})
	return err
}

// CollectRun reads existing independent custody. Its public MCP read-only
// contract never starts a transfer or releases on completion metadata alone.
func (s *Server) CollectRun(ctx context.Context, id, card, key string) (CollectResult, error) {
	return s.collectRun(ctx, id, card, key, false)
}

// TransferRun is retained solely for W9 fake composition. It submits one bounded transfer under the same
// collect key. UNKNOWN permits only readback, never another transfer.
func (s *Server) TransferRun(ctx context.Context, id, card, key string) (CollectResult, error) {
	if _, ok := s.ssh.(*FakeCustodyTransport); !ok {
		return CollectResult{}, ErrUnsupportedRunContract
	}
	return s.collectRun(ctx, id, card, key, true)
}

// retainRun is reached only by the explicit MCP write tool. It retains W2's
// original collect key and operation format; collect_run remains read-only.
func (s *Server) retainRun(ctx context.Context, id, card, key string) (CollectResult, error) {
	if _, ok := s.ssh.(*ForcedSSH); !ok {
		return CollectResult{}, ErrUnsupportedRunContract
	}
	held, locked := ctx.(journalContext)
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if locked {
		held.Context = ctx
		ctx = held
	}
	return s.collectRun(ctx, id, card, key, true)
}
func (s *Server) collectRun(ctx context.Context, id, card, key string, transfer bool) (CollectResult, error) {
	v, err := s.mutate(ctx, "collect_run", card, key, "collect", map[string]string{"run_id": id}, func(ctx context.Context, o *operation) (any, error) {
		r, err := s.getRun(ctx, id)
		if err != nil {
			return nil, err
		}
		if r.CardID != card || s.validateRunStep(r, card, key, "collect") != nil || !terminal(r.Status) {
			return nil, ErrOutcomeUncertain
		}
		start := s.operations[stepKey(card, o.Attempt, "start")]
		if start.Unknown {
			return nil, ErrOutcomeUncertain
		}
		o.RunID = id
		if err := s.recordTerminal(ctx, start, r); err != nil {
			return nil, err
		}
		if _, production := s.ssh.(*ForcedSSH); production && (r.Status == RunStatusCanceled || r.ResultCommit == "") {
			return nil, ErrResultUnavailable
		}
		if !transfer && !s.verifiedSettlement(ctx, start) {
			return nil, ErrAttemptUnsettled
		}
		if err := s.submit(o); err != nil {
			return nil, err
		}
		if production, ok := s.ssh.(*ForcedSSH); ok && transfer {
			if _, err := production.collectCustody(ctx, s, o, *start.Start, r); err != nil {
				return nil, ErrOutcomeUncertain
			}
		} else if collector, ok := s.ssh.(custodyCollector); ok && transfer {
			if _, err := collector.CollectCustody(ctx, *start.Start, r); err != nil {
				return nil, ErrOutcomeUncertain
			}
		}
		return s.observeCollection(ctx, o, r)
	})
	if err != nil {
		return CollectResult{}, err
	}
	return v.(CollectResult), nil
}
func (s *Server) observeCollection(ctx context.Context, o *operation, r RunRecord) (CollectResult, error) {
	start := s.operations[stepKey(o.Card, o.Attempt, "start")]
	if start == nil || start.Unknown || s.recordTerminal(ctx, start, r) != nil || !s.verifiedSettlement(ctx, start) {
		return CollectResult{}, ErrOutcomeUncertain
	}
	s.releaseRun(ctx, r.RunID)
	return CollectResult{RunID: r.RunID, Status: r.Status}, nil
}
func (s *Server) ReconcileWorker(ctx context.Context, id int, card string) (WorkerView, error) {
	if err := validateVMID(id); err != nil {
		return WorkerView{}, err
	}
	unlock, err := s.lockFor(ctx)
	if err != nil {
		return WorkerView{}, err
	}
	defer unlock()
	g, err := s.proxmox.GetGuest(ctx, id)
	if err != nil {
		return WorkerView{}, err
	}
	if err = validateGuest(g, id, card, ""); err != nil {
		return WorkerView{}, err
	}
	return workerView(g), nil
}
func (s *Server) ReconcileCreate(ctx context.Context, card string, attempt int) (WorkerView, error) {
	v, err := s.reconcile(ctx, card, stepKey(card, attempt, "create"))
	if err != nil {
		return WorkerView{}, err
	}
	return v.(WorkerView), nil
}
func (s *Server) ReconcileRun(ctx context.Context, id string) (RunRecord, error) {
	return s.GetRun(ctx, id)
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
func (s *Server) callTool(ctx context.Context, name string, arguments json.RawMessage) (any, error) {
	args := map[string]any{}
	if len(bytesTrimSpaceJSON(arguments)) != 0 && string(bytesTrimSpaceJSON(arguments)) != "null" {
		decoder := json.NewDecoder(strings.NewReader(string(arguments)))
		decoder.UseNumber()
		token, err := decoder.Token()
		if err != nil || token != json.Delim('{') {
			return nil, ErrInvalidArguments
		}
		for decoder.More() {
			token, err = decoder.Token()
			key, ok := token.(string)
			if err != nil || !ok {
				return nil, ErrInvalidArguments
			}
			if _, duplicate := args[key]; duplicate {
				return nil, ErrInvalidArguments
			}
			var value any
			if decoder.Decode(&value) != nil {
				return nil, ErrInvalidArguments
			}
			args[key] = value
		}
		if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
			return nil, ErrInvalidArguments
		}
		var extra struct{}
		if err := decoder.Decode(&extra); err != io.EOF {
			return nil, fmt.Errorf("%w: arguments must be one JSON object", ErrInvalidArguments)
		}
	}
	for _, option := range []string{"reuse_worker", "switch_harness", "reuse", "switching"} {
		if _, requested := args[option]; requested {
			return nil, ErrV1Unsupported
		}
	}
	switch name {
	case "reuse_worker", "switch_harness":
		return nil, ErrV1Unsupported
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
	case "reconcile_worker", "reconcile_run":
		card, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		steps := []string{"create", "destroy", "snapshot", "rollback"}
		if name == "reconcile_run" {
			steps = []string{"start", "cancel", "collect"}
		}
		matched := false
		for _, step := range steps {
			if _, err := parseStepKey(card, key, step); err == nil {
				matched = true
				break
			}
		}
		if !matched {
			return nil, ErrInvalidArguments
		}
		return s.reconcile(ctx, card, key)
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
		return map[string]any{"snapshot": snapshotName(label, key), "vmid": 101}, nil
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
		return map[string]any{"rollback": snapshot, "vmid": 101}, nil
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
		workerID, err := callInt(args, "worker_id")
		if err != nil {
			return nil, err
		}
		objectiveSHA256, err := callString(args, "objective_sha256", true)
		if err != nil {
			return nil, err
		}
		rec, err := s.StartRun(ctx, StartRunRequest{WorkerID: workerID, ObjectiveSHA256: objectiveSHA256, Host: host, Harness: Harness(harness), Repo: repo, BaseRef: baseRef, ObjectiveFile: objectiveFile, CardID: cardID, IdempotencyKey: key})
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
		return out, nil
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
	case "collect_run", "retain_run":
		id, err := callString(args, "run_id", true)
		if err != nil {
			return nil, err
		}
		card, err := callString(args, "card_id", true)
		if err != nil {
			return nil, err
		}
		key, err := callString(args, "idempotency_key", true)
		if err != nil {
			return nil, err
		}
		if name == "retain_run" {
			return s.retainRun(ctx, id, card, key)
		}
		return s.CollectRun(ctx, id, card, key)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func bytesTrimSpaceJSON(raw json.RawMessage) json.RawMessage {
	return json.RawMessage(bytes.TrimSpace(raw))
}

func (s *Server) hasToken(text string) bool {
	s.mutex.Lock()
	defer s.mutex.Unlock()
	for _, secret := range append([]string{s.token}, s.config.Secrets...) {
		if secret == "" {
			continue
		}
		encoded, _ := json.Marshal(secret)
		if strings.Contains(text, secret) || strings.Contains(text, string(encoded[1:len(encoded)-1])) {
			return true
		}
	}
	return false
}
func safeError(err error) error {
	var admission *AdmissionError
	if errors.As(err, &admission) {
		return admission
	}
	for _, known := range []error{ErrResultUnavailable, ErrV1Unsupported, ErrAttemptUnsettled, ErrUnsupportedRunContract, ErrOutcomeUncertain, ErrInvalidArguments, ErrVMIDRefused, ErrPoolMismatch, ErrTagMismatch, ErrNotFound, ErrIdempotencyConflict, ErrLimitExceeded, ErrUnknownUnresolved} {
		if errors.Is(err, known) {
			return known
		}
	}
	return errors.New("tool execution failed")
}

// RefuseToolCall audits dispatch refusals with a fixed identity and no caller data.
func (s *Server) RefuseToolCall() error {
	unlock, err := s.lock()
	if err != nil {
		return err
	}
	defer unlock()
	return s.refuseToolCall()
}

func (s *Server) refuseToolCall() error {
	if err := s.audit.Write("scheduler", "invalid", "", "refused", 0, "", time.Now()); err != nil {
		return ErrOutcomeUncertain
	}
	return ErrInvalidArguments
}

// CallTool is the single audit/reply boundary, including rejected arguments.
func (s *Server) CallTool(ctx context.Context, name string, args json.RawMessage) (value any, err error) {
	unlock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	known := name == "reuse_worker" || name == "switch_harness"
	for _, tool := range ToolTable() {
		if tool.Name == name {
			known = true
			break
		}
	}
	if !known {
		return nil, s.refuseToolCall()
	}
	start := time.Now()
	profile := "scheduler"
	card := ""
	run := ""
	vmid := 0
	audited := false
	var target *operation
	ctx = context.WithValue(ctx, auditTargetContext{}, func(o *operation) { target = o })
	finish := func() error {
		audited = true
		if target != nil {
			if target.VMID != 0 {
				vmid = target.VMID
			}
			if target.RunID != "" {
				run = target.RunID
			} else if target.Start != nil {
				run = runIdentity(*target.Start)
			}
			if target.Kind == "snapshot_vm101" || target.Kind == "rollback_vm101" {
				vmid = 101
			}
		}
		result := "ok"
		if err != nil {
			result = "error"
			if errors.Is(err, ErrInvalidArguments) {
				result = "refused"
			}
			if errors.Is(err, ErrOutcomeUncertain) {
				result = "uncertain"
			}
			err = safeError(err)
			// An error's zero-value result must not replace the pinned target.
			value = nil
		}
		encoded, e := json.Marshal(value)
		if e != nil || len(encoded) > 1<<19 {
			value = nil
			err = ErrOutcomeUncertain
			result = "uncertain"
		} else if s.hasToken(string(encoded)) {
			value = nil
			err = ErrOutcomeUncertain
			result = "uncertain"
		}
		if g, ok := value.(WorkerView); ok {
			vmid = g.VMID
			profile = string(g.Profile)
			card = g.CardID
		}
		if r, ok := value.(TailResult); ok {
			run = r.RunID
		}
		if r, ok := value.(CollectResult); ok {
			run = r.RunID
		}
		if r, ok := value.(RunRecord); ok {
			run = r.RunID
			card = r.CardID
		}
		if m, ok := value.(map[string]any); ok {
			if id, ok := m["vmid"].(int); ok {
				vmid = id
			}
			if id, ok := m["run_id"].(string); ok {
				run = id
			}
		}
		if !identifier.MatchString(card) || s.hasToken(card) {
			card = ""
		}
		if !identifier.MatchString(run) || s.hasToken(run) {
			run = ""
		}
		if !identifier.MatchString(name) || s.hasToken(name) {
			name = "invalid"
		}
		if !identifier.MatchString(card) {
			card = ""
		}
		if !identifier.MatchString(run) {
			run = ""
		}
		if e = s.audit.Write(profile, name, card, result, vmid, run, start); e != nil {
			value = nil
			err = ErrOutcomeUncertain
		}
		return err
	}
	defer func() {
		if !audited {
			_ = finish()
		}
	}()
	ctx = context.WithValue(ctx, auditFenceContext{}, func(v any) error {
		value = v
		return finish()
	})
	var metadata map[string]any
	_ = json.Unmarshal(args, &metadata)
	card, _ = metadata["card_id"].(string)
	run, _ = metadata["run_id"].(string)
	if id, ok := metadata["vmid"].(float64); ok && id == float64(int(id)) {
		vmid = int(id)
	}
	if name == "snapshot_vm101" || name == "rollback_vm101" {
		vmid = 101
	}
	if s.audit == nil || s.audit.writer == nil {
		return nil, ErrOutcomeUncertain
	}
	if s.hasToken(string(args)) {
		return nil, ErrInvalidArguments
	}
	return s.callTool(journalContext{ctx, s, s.lockFile}, name, args)
}
