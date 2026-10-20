package opsmcp

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

const journalVersion = 2

var (
	ErrAttemptUnsettled = errors.New("attempt_not_settled: terminal confirmation and durable result custody are required")
	ErrV1Unsupported    = errors.New("unsupported_v1: idle worker reuse and in-run harness switching are not supported; create a fresh worker per settled attempt")
)

// AttemptSettler is trusted adapter evidence, never a caller-supplied flag.
// Settled must attest authoritative terminal state AND independent durable result
// custody for the complete pinned request/run. The server also checks terminal
// state and identity. Production returns false until custody is implemented.
type AttemptSettler interface {
	Settled(context.Context, StartRunRequest, RunRecord) (bool, error)
	CustodyReceipt(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error)
}

// CustodyReceipt is a trusted adapter's reference to independently retained
// results for the complete pinned request. It contains no credentials or paths.
// The reference alone is not evidence; it is accepted only with Settled=true.
type CustodyReceipt struct {
	RunID     string
	Reference string
}

func persistedSettlement(o *operation) bool {
	return o != nil && o.Kind == "start_run" && !o.Unknown && o.Start != nil && o.RunID != "" &&
		o.Terminal != nil && validateRun(*o.Terminal, o.RunID, o.Start) == nil && terminal(o.Terminal.Status) &&
		o.Custody != nil && o.Custody.RunID == o.RunID && identifier.MatchString(o.Custody.Reference)
}

// recordTerminal runs under the journal lock. Save authoritative terminal state
// immediately, then save independent custody if available. Neither Released nor
// metadata-only collection can manufacture custody. Partial evidence is safe to
// retain, but cannot authorize destruction or a new attempt.
func (s *Server) recordTerminal(ctx context.Context, o *operation, rec RunRecord) error {
	if o == nil || o.Start == nil || validateRun(rec, o.RunID, o.Start) != nil || !terminal(rec.Status) {
		return ErrOutcomeUncertain
	}
	if o.Terminal != nil && *o.Terminal != rec {
		return ErrOutcomeUncertain
	}
	if o.Terminal == nil {
		o.Terminal = &rec
		if err := s.save(); err != nil {
			o.Terminal = nil
			return ErrOutcomeUncertain
		}
	}
	if o.Custody != nil {
		return nil
	}
	checker, ok := s.ssh.(AttemptSettler)
	if !ok {
		return nil
	}
	settled, err := checker.Settled(ctx, *o.Start, rec)
	if err != nil || !settled {
		return nil
	}
	receipt, err := checker.CustodyReceipt(ctx, *o.Start, rec)
	if err != nil || receipt.RunID != o.RunID || !identifier.MatchString(receipt.Reference) || s.hasToken(receipt.Reference) {
		return ErrOutcomeUncertain
	}
	o.Custody = &receipt
	if err := s.save(); err != nil {
		o.Custody = nil
		return ErrOutcomeUncertain
	}
	return nil
}

func stepKey(card string, attempt int, step string) string {
	return card + ":attempt:" + strconv.Itoa(attempt) + ":" + step
}

// parseStepKey accepts exactly one canonical positive attempt number. Old keys
// are incompatible, not aliases for attempt 1. Keep the number portable to 32-bit.
func parseStepKey(card, key, step string) (int, error) {
	parts := strings.Split(key, ":")
	if !identifier.MatchString(card) || len(parts) != 4 || parts[0] != card || parts[1] != "attempt" || parts[3] != step {
		return 0, ErrInvalidArguments
	}
	n, err := strconv.ParseInt(parts[2], 10, 32)
	if err != nil || n < 1 || strconv.FormatInt(n, 10) != parts[2] {
		return 0, ErrInvalidArguments
	}
	return int(n), nil
}

func operationStep(kind string) string {
	switch kind {
	case "create_worker":
		return "create"
	case "destroy_worker":
		return "destroy"
	case "start_run":
		return "start"
	case "cancel_run":
		return "cancel"
	case "collect_run":
		return "collect"
	case "snapshot_vm101":
		return "snapshot"
	case "rollback_vm101":
		return "rollback"
	default:
		return ""
	}
}

// attemptSettled is separate from operation reconciliation and Released. Neither
// clearing UNKNOWN nor reading completion metadata proves durable result custody.
// Call under the journal lock. Persist evidence while the worker exists; once
// settled, admission needs only the journal, even after the worker disappears.
func (s *Server) attemptSettled(ctx context.Context, o *operation) bool {
	if o == nil || o.Unknown || o.Start == nil || o.RunID == "" {
		return false
	}
	if persistedSettlement(o) {
		return true
	}
	if create := s.operations[stepKey(o.Card, o.Attempt, "create")]; create != nil && create.Released {
		// Legacy/partial evidence after destruction stays unresolved. Never
		// contact a removed endpoint (or a new worker using its address).
		return false
	}
	var rec RunRecord
	if o.Terminal != nil {
		rec = *o.Terminal
	} else {
		var err error
		rec, err = s.ssh.GetRun(ctx, o.RunID)
		if err != nil {
			return false
		}
	}
	return s.recordTerminal(ctx, o, rec) == nil && persistedSettlement(o)
}

// admitAttempt runs only for a NEW create/start key, under the shared journal
// lock. A replacement card has no trustworthy lineage today, so this conservative
// v1 gate blocks new admissions journal-wide while ANY run is unsettled or any
// operation is UNKNOWN. It never blocks original-identity readback/cancellation.
func (s *Server) admitAttempt(ctx context.Context, kind, card string, attempt int) error {
	latest := 0
	for _, prior := range s.operations {
		if prior.Unknown {
			return ErrOutcomeUncertain
		}
	}
	for _, prior := range s.operations {
		if prior.Kind == "start_run" && !s.attemptSettled(ctx, prior) {
			return ErrAttemptUnsettled
		}
		if prior.Card == card && (prior.Kind == "start_run" || prior.Kind == "create_worker") && prior.Attempt > latest {
			latest = prior.Attempt
		}
	}
	if attempt < latest || int64(attempt) > int64(latest)+1 {
		return ErrInvalidArguments
	}
	if attempt > 1 && attempt > latest {
		if !s.attemptSettled(ctx, s.operations[stepKey(card, latest, "start")]) {
			return ErrAttemptUnsettled
		}
	}
	for _, prior := range s.operations {
		if prior.Card != card {
			continue
		}
		if prior.Kind == "create_worker" && prior.Attempt < attempt && !prior.Released {
			return ErrV1Unsupported
		}
		if kind == "create_worker" && prior.Kind == "start_run" && prior.Attempt == attempt {
			return ErrV1Unsupported
		}
	}
	return nil
}

// A host already pinned to a run cannot be adopted for another run/card. Host
// generation/enrollment is W4 work; v1 deliberately has no host-reuse override.
func (s *Server) admitHost(r StartRunRequest) error {
	for _, prior := range s.operations {
		if prior.Kind == "start_run" && prior.Start != nil && prior.Start.Host == r.Host {
			return ErrV1Unsupported
		}
	}
	return nil
}

func (s *Server) validateRunStep(rec RunRecord, card, key, step string) error {
	attempt, err := parseStepKey(card, key, step)
	if err != nil {
		return err
	}
	o := s.operations[stepKey(card, attempt, "start")]
	if o == nil || o.Start == nil || validateRun(rec, o.RunID, o.Start) != nil {
		return ErrOutcomeUncertain
	}
	return nil
}
