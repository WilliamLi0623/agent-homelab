package sessionruntime

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/codex-homelab/internal/store"
)

var (
	ErrBootstrapConfiguration         = errors.New("session bootstrap configuration is invalid")
	ErrBootstrapBinding               = errors.New("session bootstrap binding is stale or mismatched")
	ErrBootstrapCheckpointPersistence = errors.New("session bootstrap UNKNOWN checkpoint persistence could not be confirmed")
	bootstrapDigestPattern            = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const bootstrapPersistenceTimeout = 3 * time.Second

// BootstrapDriver owns the external per-stage action and its read-only
// reconciliation. Apply must not be invoked unless the store granted a fresh
// stage claim. VerifyIdentity confirms the target is still owned by binding.
type BootstrapDriver interface {
	Apply(context.Context, store.SessionRuntimeBinding, store.SessionBootstrapStage) (store.SessionBootstrapEvidence, error)
	Observe(context.Context, store.SessionRuntimeBinding, store.SessionBootstrapStage) (store.SessionBootstrapEvidence, bool, error)
	VerifyIdentity(context.Context, store.SessionRuntimeBinding) error
}

// BootstrapCoordinator records and reconciles the ordered guest production
// bootstrap. Completion here says nothing about runtime readiness or account
// login; those remain separate checks.
type BootstrapCoordinator struct {
	store  *store.Store
	driver BootstrapDriver
	mu     sync.Mutex
}

func NewBootstrapCoordinator(db *store.Store, driver BootstrapDriver) (*BootstrapCoordinator, error) {
	if db == nil || driver == nil {
		return nil, ErrBootstrapConfiguration
	}
	return &BootstrapCoordinator{store: db, driver: driver}, nil
}

// Ensure advances the fixed ordered production bootstrap for the exact
// current binding. Existing INTENT or UNKNOWN stages are only observed; they
// are never applied again.
func (c *BootstrapCoordinator) Ensure(ctx context.Context, expected store.SessionRuntimeBinding) error {
	if c == nil || c.store == nil || c.driver == nil || ctx == nil || !validBootstrapBinding(expected) {
		return ErrBootstrapConfiguration
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	for _, stage := range bootstrapStages() {
		current, err := c.currentBinding(ctx, expected)
		if err != nil {
			return err
		}
		checkpoint, newlyClaimed, err := c.store.BeginSessionBootstrapStage(ctx, current.ID, current.Generation, stage)
		if err != nil {
			return c.stageFailure(ctx, current, stage, "checkpoint")
		}
		if checkpoint.Status == store.SessionBootstrapComplete {
			continue
		}
		if checkpoint.Status != store.SessionBootstrapIntent && checkpoint.Status != store.SessionBootstrapUnknown {
			return bootstrapStageError(stage, "checkpoint")
		}

		current, err = c.currentBinding(ctx, expected)
		if err != nil {
			if newlyClaimed {
				if persistErr := c.preserveUnknown(ctx, expected, stage); persistErr != nil {
					return bootstrapCheckpointFailure(stage, "binding")
				}
			}
			return err
		}
		if err := c.driver.VerifyIdentity(ctx, current); err != nil {
			return c.stageFailure(ctx, expected, stage, "driver_identity")
		}
		// Re-read after ownership verification so a replaced generation cannot
		// inherit authority from a check against its predecessor.
		current, err = c.currentBinding(ctx, expected)
		if err != nil {
			if newlyClaimed {
				if persistErr := c.preserveUnknown(ctx, expected, stage); persistErr != nil {
					return bootstrapCheckpointFailure(stage, "binding")
				}
			}
			return err
		}

		if newlyClaimed {
			evidence, applyErr := c.driver.Apply(ctx, current, stage)
			if applyErr != nil {
				logBootstrapDriverError(current, stage, "apply", applyErr)
				return c.stageFailure(ctx, expected, stage, "driver")
			}
			if !validBootstrapEvidence(evidence) {
				return c.stageFailure(ctx, expected, stage, "invalid_evidence")
			}
			if err := c.store.CompleteSessionBootstrapStage(ctx, current.ID, current.Generation, stage, store.SessionBootstrapIntent, evidence); err != nil {
				return c.stageFailure(ctx, expected, stage, "checkpoint")
			}
			continue
		}

		evidence, verified, observeErr := c.driver.Observe(ctx, current, stage)
		if observeErr != nil {
			logBootstrapDriverError(current, stage, "observe", observeErr)
			return c.stageFailure(ctx, expected, stage, "driver")
		}
		if !verified {
			return c.stageFailure(ctx, expected, stage, "outcome_unknown")
		}
		if !validBootstrapEvidence(evidence) {
			return c.stageFailure(ctx, expected, stage, "invalid_evidence")
		}
		if err := c.store.CompleteSessionBootstrapStage(ctx, current.ID, current.Generation, stage, checkpoint.Status, evidence); err != nil {
			return c.stageFailure(ctx, expected, stage, "checkpoint")
		}
	}
	return nil
}

// Reconcile resolves only checkpoints that already exist. It never creates a
// claim and never calls Apply, making it suitable for resume and UNKNOWN paths.
func (c *BootstrapCoordinator) Reconcile(ctx context.Context, expected store.SessionRuntimeBinding) error {
	if c == nil || c.store == nil || c.driver == nil || ctx == nil || !validBootstrapBinding(expected) {
		return ErrBootstrapConfiguration
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	stages := bootstrapStages()
	checkpoints := make([]store.SessionBootstrapCheckpoint, len(stages))
	// Checkpoints are claimed strictly in order, so an interrupted bootstrap
	// leaves a contiguous prefix. Resolve that prefix; stages after it were
	// never claimed and are reported as incomplete, never applied here.
	claimed := len(stages)
	for i, stage := range stages {
		current, err := c.currentBinding(ctx, expected)
		if err != nil {
			return err
		}
		checkpoint, err := c.store.GetSessionBootstrapStage(ctx, current.ID, current.Generation, stage)
		if err != nil {
			if claimed == len(stages) && i > 0 {
				claimed = i
				continue
			}
			if claimed < len(stages) {
				continue
			}
			return bootstrapStageError(stage, "checkpoint_missing")
		}
		if claimed < len(stages) {
			return bootstrapStageError(stage, "checkpoint_out_of_order")
		}
		if checkpoint.Status != store.SessionBootstrapComplete && checkpoint.Status != store.SessionBootstrapIntent && checkpoint.Status != store.SessionBootstrapUnknown {
			return bootstrapStageError(stage, "checkpoint")
		}
		if checkpoint.Status == store.SessionBootstrapComplete && !validBootstrapEvidence(checkpoint.Evidence) {
			return bootstrapStageError(stage, "invalid_evidence")
		}
		checkpoints[i] = checkpoint
	}

	for i, stage := range stages[:claimed] {
		checkpoint := checkpoints[i]
		if checkpoint.Status == store.SessionBootstrapComplete {
			continue
		}
		current, err := c.currentBinding(ctx, expected)
		if err != nil {
			return err
		}
		if err := c.driver.VerifyIdentity(ctx, current); err != nil {
			return c.stageFailure(ctx, expected, stage, "driver_identity")
		}
		current, err = c.currentBinding(ctx, expected)
		if err != nil {
			if persistErr := c.preserveUnknown(ctx, expected, stage); persistErr != nil {
				return bootstrapCheckpointFailure(stage, "binding")
			}
			return err
		}
		evidence, verified, observeErr := c.driver.Observe(ctx, current, stage)
		if observeErr != nil {
			logBootstrapDriverError(current, stage, "observe", observeErr)
			return c.stageFailure(ctx, expected, stage, "driver")
		}
		if !verified {
			return c.stageFailure(ctx, expected, stage, "outcome_unknown")
		}
		if !validBootstrapEvidence(evidence) {
			return c.stageFailure(ctx, expected, stage, "invalid_evidence")
		}
		if err := c.store.CompleteSessionBootstrapStage(ctx, current.ID, current.Generation, stage, checkpoint.Status, evidence); err != nil {
			return c.stageFailure(ctx, expected, stage, "checkpoint")
		}
	}
	if claimed < len(stages) {
		return fmt.Errorf("stage %s and later were never claimed: %w", stages[claimed], errors.Join(ErrBootstrapIncomplete, ErrOutcomeUnknown))
	}
	return nil
}

// VerifyReady requires every bootstrap checkpoint to be COMPLETE for the exact
// runtime generation, and proves that each one whose observation is still valid
// after network release matches a fresh read-only observation. Stages whose
// observation itself requires the pre-release fence are proven historically by
// their COMPLETE checkpoint (see bootstrapStageObservedOnlyWhileFenced). It
// never applies a stage or changes checkpoint state. This is technical
// guest/App Server transport readiness only; account identity and
// authenticated model turns remain separate acceptance gates.
func (c *BootstrapCoordinator) VerifyReady(ctx context.Context, expected store.SessionRuntimeBinding) error {
	if c == nil || c.store == nil || c.driver == nil || ctx == nil || !validBootstrapBinding(expected) {
		return ErrBootstrapConfiguration
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	checkpoints := make([]store.SessionBootstrapCheckpoint, len(bootstrapStages()))
	for i, stage := range bootstrapStages() {
		current, err := c.currentBinding(ctx, expected)
		if err != nil {
			return err
		}
		checkpoint, err := c.store.GetSessionBootstrapStage(ctx, current.ID, current.Generation, stage)
		if err != nil || checkpoint.Status != store.SessionBootstrapComplete || !validBootstrapEvidence(checkpoint.Evidence) {
			return bootstrapStageError(stage, "readiness_checkpoint")
		}
		checkpoints[i] = checkpoint
	}

	current, err := c.currentBinding(ctx, expected)
	if err != nil {
		return err
	}
	if err := c.driver.VerifyIdentity(ctx, current); err != nil {
		return ErrBootstrapBinding
	}
	for i, stage := range bootstrapStages() {
		if bootstrapStageObservedOnlyWhileFenced(stage) {
			continue
		}
		current, err = c.currentBinding(ctx, expected)
		if err != nil {
			return err
		}
		evidence, verified, observeErr := c.driver.Observe(ctx, current, stage)
		if observeErr != nil || !verified || !validBootstrapEvidence(evidence) || evidence != checkpoints[i].Evidence {
			return bootstrapStageError(stage, "readiness_observation")
		}
	}
	return nil
}

// bootstrapStageObservedOnlyWhileFenced reports the stages whose observation
// verifies the link_down isolation proof that network_enabled deliberately
// releases (isolation itself and the guest-console stages bound to it), so they
// can never be re-observed on a released guest. The image backup is a
// Controller-local durable readback and is deliberately not listed: it stays
// observable, and a missing or changed backup must prevent readiness.
func bootstrapStageObservedOnlyWhileFenced(stage store.SessionBootstrapStage) bool {
	switch stage {
	case store.SessionBootstrapIsolation, store.SessionBootstrapGuestIdentity, store.SessionBootstrapHostPin, store.SessionBootstrapImageSanitized:
		return true
	}
	return false
}

func (c *BootstrapCoordinator) currentBinding(ctx context.Context, expected store.SessionRuntimeBinding) (store.SessionRuntimeBinding, error) {
	current, err := c.store.GetSessionRuntimeBinding(ctx, expected.SessionID, expected.EpochID)
	if err != nil || current.State == "DELETED" || current.ID != expected.ID || current.SessionID != expected.SessionID || current.EpochID != expected.EpochID || current.Generation != expected.Generation || current.VMID != expected.VMID {
		return store.SessionRuntimeBinding{}, ErrBootstrapBinding
	}
	return current, nil
}

func (c *BootstrapCoordinator) preserveUnknown(ctx context.Context, binding store.SessionRuntimeBinding, stage store.SessionBootstrapStage) error {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bootstrapPersistenceTimeout)
	defer cancel()
	if err := c.store.MarkSessionBootstrapStageUnknown(persistCtx, binding.ID, binding.Generation, stage, store.SessionBootstrapIntent); err == nil {
		return nil
	}
	checkpoint, err := c.store.GetSessionBootstrapStage(persistCtx, binding.ID, binding.Generation, stage)
	if err == nil && checkpoint.Generation == binding.Generation && checkpoint.Status == store.SessionBootstrapUnknown {
		return nil
	}
	return ErrBootstrapCheckpointPersistence
}

// ErrBootstrapIncomplete means every claimed stage is resolved but later
// stages were never claimed: the bootstrap was interrupted, not ambiguous.
var ErrBootstrapIncomplete = errors.New("Session bootstrap is incomplete")

// bootstrapErrorClasses are the typed causes a stage failure may carry. Only
// their names are logged: driver error text can contain upstream values and
// must never reach logs.
var bootstrapErrorClasses = []struct {
	name string
	err  error
}{
	{"console_ownership", ErrConsoleOwnership}, {"console_not_running", ErrConsoleNotRunning},
	{"console_mode", ErrConsoleMode}, {"console_handshake", ErrConsoleHandshake},
	{"console_malformed_output", ErrConsoleMalformedOutput}, {"console_identity_mismatch", ErrConsoleIdentityMismatch},
	{"console_output_limit", ErrConsoleOutputLimit}, {"console_canceled", ErrConsoleCanceled},
	{"console_disconnected", ErrConsoleDisconnected}, {"host_key_isolation", ErrBootstrapHostKeyIsolation},
	{"guest_address", ErrBootstrapGuestAddress}, {"guest_identity_command", errBootstrapGuestIdentityCommand},
	{"ssh_material_invalid", ErrSSHMaterialInvalid}, {"ssh_material_exists", ErrSSHMaterialExists},
	{"ssh_material_unknown", ErrSSHMaterialUnknown}, {"guest_locked", ErrGuestLocked},
	{"backup", errBootstrapBackup}, {"archive_invalid", errBootstrapArchiveInvalid},
	{"archive_stream", errBootstrapArchiveStream}, {"image_sanitize_command", errBootstrapImageSanitizeCommand},
	{"artifact", errBootstrapArtifact}, {"codex_install", errBootstrapCodexInstall},
	{"helper_artifact", errBootstrapHelperArtifact}, {"host_pin", errBootstrapHostPin},
	{"guest_identity_stage", errBootstrapGuestIdentityStage}, {"image_stage", errBootstrapImageStage},
	{"network_stage", errBootstrapNetworkStage}, {"helper_stage", errBootstrapHelperStage},
	{"artifact_stage", errBootstrapArtifactStage}, {"transport_stage", errBootstrapTransportStage},
	{"bootstrap_binding", ErrBootstrapBinding}, {"outcome_unknown", ErrOutcomeUnknown},
	{"context_canceled", context.Canceled}, {"deadline_exceeded", context.DeadlineExceeded},
}

func bootstrapErrorClass(err error) string {
	var classes []string
	for _, class := range bootstrapErrorClasses {
		if errors.Is(err, class.err) {
			classes = append(classes, class.name)
		}
	}
	var statusErr *proxmoxHTTPError
	if errors.As(err, &statusErr) {
		classes = append(classes, fmt.Sprintf("proxmox_http_%d", statusErr.StatusCode))
	}
	if len(classes) == 0 {
		return "unclassified"
	}
	return strings.Join(classes, ",")
}

// logBootstrapDriverError records only the typed class of a stage failure.
func logBootstrapDriverError(binding store.SessionRuntimeBinding, stage store.SessionBootstrapStage, step string, err error) {
	log.Printf("Session bootstrap %s %s binding=%q generation=%q vmid=%d failed: %s", stage, step, binding.ID, binding.Generation, binding.VMID, bootstrapErrorClass(err))
}

func (c *BootstrapCoordinator) stageFailure(ctx context.Context, binding store.SessionRuntimeBinding, stage store.SessionBootstrapStage, class string) error {
	if err := c.preserveUnknown(ctx, binding, stage); err != nil {
		return bootstrapCheckpointFailure(stage, class)
	}
	return bootstrapStageError(stage, class)
}

func bootstrapCheckpointFailure(stage store.SessionBootstrapStage, class string) error {
	return fmt.Errorf("bootstrap stage %s %s; durable UNKNOWN checkpoint could not be confirmed: %w", stage, class, errors.Join(ErrOutcomeUnknown, ErrBootstrapCheckpointPersistence))
}

func bootstrapStages() []store.SessionBootstrapStage {
	return []store.SessionBootstrapStage{
		store.SessionBootstrapIsolation,
		store.SessionBootstrapGuestIdentity,
		store.SessionBootstrapHostPin,
		store.SessionBootstrapImageBackup,
		store.SessionBootstrapImageSanitized,
		store.SessionBootstrapNetworkEnabled,
		store.SessionBootstrapHelperVerified,
		store.SessionBootstrapArtifactVerified,
		store.SessionBootstrapTransportVerified,
	}
}

func validBootstrapBinding(binding store.SessionRuntimeBinding) bool {
	return binding.ID != "" && binding.SessionID != "" && binding.EpochID != "" && binding.Generation != "" && binding.VMID >= store.SessionVMIDMin && binding.VMID <= store.SessionVMIDMax
}

func validBootstrapEvidence(evidence store.SessionBootstrapEvidence) bool {
	return bootstrapDigestPattern.MatchString(evidence.SHA256)
}

func bootstrapStageError(stage store.SessionBootstrapStage, class string) error {
	return fmt.Errorf("bootstrap stage %s %s: %w", stage, class, ErrOutcomeUnknown)
}
