package opsmcp

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/WilliamLi0623/codex-homelab/internal/resultcustody"
)

type CustodyReceipt = resultcustody.Receipt

// BundleSource is the fake transport's bounded immutable worker export. It must
// describe the completed pinned result and open exactly those bytes. The storage
// adapter independently verifies the bytes; source metadata cannot release a run.
type BundleSource interface {
	Describe(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error)
	Open(context.Context, CustodyReceipt) (io.ReadCloser, error)
}

type custodyVerifier interface {
	VerifyCustody(context.Context, StartRunRequest, RunRecord, CustodyReceipt) error
}
type custodyCollector interface {
	CollectCustody(context.Context, StartRunRequest, RunRecord) (CustodyReceipt, error)
}

func validCustody(r CustodyReceipt, req StartRunRequest, rec RunRecord) bool {
	n := nativeRequest(req)
	return n.Validate() == nil && r.Validate() == nil && r.RunID == rec.RunID && r.RunID == n.RunID &&
		r.CardID == req.CardID && r.Attempt == n.Attempt && r.RequestHash == n.Hash() && r.Base == req.BaseRef &&
		r.Status == string(rec.Status) && r.Result == rec.ResultCommit
}

// FakeCustodyTransport composes source-only contract tests. It is deliberately
// absent from production constructors/configuration. ForcedSSH retains its own
// start, collect and settlement refusal and cannot be wrapped here.
type FakeCustodyTransport struct {
	SSHExecutor
	Source  BundleSource
	Storage resultcustody.Storage
}

func (f *FakeCustodyTransport) ObserveCancellation(ctx context.Context, req StartRunRequest) (CancellationObservation, error) {
	if f.ValidateStart(req) != nil {
		return CancellationObservation{}, ErrUnsupportedRunContract
	}
	observer, ok := f.SSHExecutor.(cancellationObserver)
	if !ok {
		return CancellationObservation{}, ErrUnsupportedRunContract
	}
	return observer.ObserveCancellation(ctx, req)
}

func (f *FakeCustodyTransport) ValidateStart(req StartRunRequest) error {
	if _, production := f.SSHExecutor.(*ForcedSSH); production {
		return ErrUnsupportedRunContract
	}
	if v, ok := f.SSHExecutor.(interface{ ValidateStart(StartRunRequest) error }); ok {
		if err := v.ValidateStart(req); err != nil {
			return err
		}
	}
	return nativeRequest(req).Validate()
}
func (f *FakeCustodyTransport) CustodyReceipt(ctx context.Context, req StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	if f.Storage == nil || f.ValidateStart(req) != nil {
		return CustodyReceipt{}, ErrUnsupportedRunContract
	}
	n := nativeRequest(req)
	r, err := f.Storage.Read(ctx, stepKey(req.CardID, int(n.Attempt), "collect"))
	if err != nil || !validCustody(r, req, rec) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	return r, nil
}
func (f *FakeCustodyTransport) Settled(ctx context.Context, req StartRunRequest, rec RunRecord) (bool, error) {
	if !terminal(rec.Status) || validateRun(rec, runIdentity(req), &req) != nil {
		return false, ErrOutcomeUncertain
	}
	_, err := f.CustodyReceipt(ctx, req, rec)
	return err == nil, err
}
func (f *FakeCustodyTransport) VerifyCustody(ctx context.Context, req StartRunRequest, rec RunRecord, want CustodyReceipt) error {
	got, err := f.CustodyReceipt(ctx, req, rec)
	if err != nil || got != want {
		return ErrOutcomeUncertain
	}
	return nil
}
func (f *FakeCustodyTransport) CollectCustody(ctx context.Context, req StartRunRequest, rec RunRecord) (CustodyReceipt, error) {
	if f.Storage == nil || f.Source == nil || f.ValidateStart(req) != nil || !terminal(rec.Status) || validateRun(rec, runIdentity(req), &req) != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	key := stepKey(req.CardID, int(nativeRequest(req).Attempt), "collect")
	if r, err := f.Storage.Read(ctx, key); err == nil {
		if !validCustody(r, req, rec) {
			return CustodyReceipt{}, ErrOutcomeUncertain
		}
		return r, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	r, err := f.Source.Describe(ctx, req, rec)
	if err != nil || !validCustody(r, req, rec) {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	src, err := f.Source.Open(ctx, r)
	if err != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	defer src.Close()
	if f.Storage.Put(ctx, r, src) != nil {
		return CustodyReceipt{}, ErrOutcomeUncertain
	}
	return f.CustodyReceipt(ctx, req, rec)
}

// Verified release is deliberately separate from finished and collected. Every
// eligibility decision rereads independent bytes, including after worker loss.
func (s *Server) verifiedSettlement(ctx context.Context, o *operation) bool {
	if !persistedSettlement(o) {
		return false
	}
	verifier, ok := s.observations().(custodyVerifier)
	return ok && verifier.VerifyCustody(ctx, *o.Start, *o.Terminal, *o.Custody) == nil
}
