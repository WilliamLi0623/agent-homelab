package opsmcp

import "context"

// ForcedSSH is configured through NewSSHExecutor and handed to NewServer. Its
// exported methods are compatibility fences, not authority to use the native
// transport. In particular, context values and request/run identifiers are data.
func (*ForcedSSH) ValidateStart(StartRunRequest) error { return ErrUnsupportedRunContract }
func (*ForcedSSH) StartRun(context.Context, StartRunRequest) (RunRecord, error) {
	return RunRecord{}, ErrUnsupportedRunContract
}
func (*ForcedSSH) GetRun(context.Context, string) (RunRecord, error) {
	return RunRecord{}, ErrUnsupportedRunContract
}
func (*ForcedSSH) FindRun(context.Context, StartRunRequest) (RunRecord, error) {
	return RunRecord{}, ErrUnsupportedRunContract
}
func (*ForcedSSH) TailRun(context.Context, string, int) ([]string, error) {
	return nil, ErrUnsupportedRunContract
}
func (*ForcedSSH) ObserveRun(context.Context, string) (P3RunObservation, error) {
	return P3RunObservation{}, ErrUnsupportedRunContract
}
func (*ForcedSSH) ObserveEvents(context.Context, string) ([]P3EventObservation, error) {
	return nil, ErrUnsupportedRunContract
}
func (*ForcedSSH) CancelRun(context.Context, string, string) error { return ErrUnsupportedRunContract }
func (*ForcedSSH) ObserveCancellation(context.Context, StartRunRequest) (CancellationObservation, error) {
	return CancellationObservation{}, ErrUnsupportedRunContract
}
func (*ForcedSSH) CollectRun(context.Context, string, string) (CollectResult, error) {
	return CollectResult{}, ErrUnsupportedRunContract
}
func (*ForcedSSH) Settled(context.Context, StartRunRequest, RunRecord) (bool, error) {
	return false, ErrUnsupportedRunContract
}
func (*ForcedSSH) CustodyReceipt(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error) {
	return CustodyReceipt{}, ErrUnsupportedRunContract
}
func (*ForcedSSH) VerifyCustody(context.Context, StartRunRequest, RunRecord, CustodyReceipt) error {
	return ErrUnsupportedRunContract
}
func (*ForcedSSH) CollectCustody(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error) {
	return CustodyReceipt{}, ErrUnsupportedRunContract
}

// Only Server constructs this observation adapter. It deliberately keeps the
// exported mutation refusals; submission calls private methods directly after
// validation and durable intent, while holding the journal lock.
type productionObservations struct {
	SSHExecutor
	ssh *ForcedSSH
}

func (s *Server) observations() SSHExecutor {
	if ssh, ok := s.ssh.(*ForcedSSH); ok {
		return productionObservations{ssh, ssh}
	}
	return s.ssh
}
func (p productionObservations) ValidateStart(r StartRunRequest) error { return p.ssh.validateStart(r) }
func (p productionObservations) GetRun(ctx context.Context, id string) (RunRecord, error) {
	return p.ssh.getRun(ctx, id)
}
func (p productionObservations) FindRun(ctx context.Context, r StartRunRequest) (RunRecord, error) {
	return p.ssh.findRun(ctx, r)
}
func (p productionObservations) TailRun(ctx context.Context, id string, n int) ([]string, error) {
	return p.ssh.tailRun(ctx, id, n)
}
func (p productionObservations) ObserveCancellation(ctx context.Context, r StartRunRequest) (CancellationObservation, error) {
	return p.ssh.observeCancellation(ctx, r)
}
func (p productionObservations) Settled(ctx context.Context, r StartRunRequest, rec RunRecord) (bool, error) {
	return p.ssh.settled(ctx, r, rec)
}
func (p productionObservations) CustodyReceipt(ctx context.Context, r StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	return p.ssh.custodyReceipt(ctx, r, rec)
}
func (p productionObservations) VerifyCustody(ctx context.Context, r StartRunRequest, rec RunRecord, receipt CustodyReceipt) error {
	return p.ssh.verifyCustody(ctx, r, rec, receipt)
}

// submitted inspects actual server state, never caller context values. The
// server has loaded/revalidated the journal generation under this same lock and
// fsynced the original intent. Native exclusive markers additionally prevent a
// second submission after uncertainty or restart.
func (s *ForcedSSH) submitted(owner *Server, o *operation, kind string) bool {
	return owner != nil && owner.ssh == s && owner.lockFile != nil && !owner.writeFailed &&
		sameLockPath(owner.lockFile) == nil && o != nil && owner.operations[o.Key] == o &&
		o.Kind == kind && o.Unknown && o.Completed == nil
}
