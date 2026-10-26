package opsmcp

import "context"

// CancellationObservation is authoritative readback, distinct from submission
// success. ForcedSSH reads the original W3 receipt and quiescence evidence.
type CancellationObservation struct {
	RunID, RequestHash, Receipt string
	Quiescent                   bool
	LiveProcesses               int
}

type cancellationObserver interface {
	ObserveCancellation(context.Context, StartRunRequest) (CancellationObservation, error)
}

func (s *Server) observeCancellation(ctx context.Context, o *operation) error {
	start := s.operations[stepKey(o.Card, o.Attempt, "start")]
	observer, ok := s.observations().(cancellationObserver)
	if !ok || start == nil || start.Start == nil {
		return ErrOutcomeUncertain
	}
	p, err := observer.ObserveCancellation(ctx, *start.Start)
	req := nativeRequest(*start.Start)
	if err != nil || p.RunID != o.RunID || p.RequestHash != req.Hash() ||
		p.Receipt != req.CancellationReceipt() || !p.Quiescent || p.LiveProcesses != 0 {
		return ErrOutcomeUncertain
	}
	o.Receipt = p.Receipt
	return nil
}
