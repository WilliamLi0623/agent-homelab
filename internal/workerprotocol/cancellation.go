package workerprotocol

import "errors"

const (
	StopQuiescent = "QUIESCENT"
	StopUnknown   = "UNKNOWN"
	StopStopping  = "STOPPING"
)

// StopRequest fences every later execution admission before the worker stops
// its owned execution domain. Repeated requests keep this exact identity.
type StopRequest struct {
	Version          int     `json:"version"`
	Binding          Binding `json:"binding"`
	OperationID      string  `json:"operation_id"`
	PreviousRevision int64   `json:"previous_revision"`
	Revision         int64   `json:"revision"`
}

func (r StopRequest) Validate() error {
	if r.Version != Version || r.Binding.Validate() != nil || !ValidID(r.OperationID) || r.PreviousRevision < 0 || r.Revision != r.PreviousRevision+1 || r.PreviousRevision > MaxTurnRevision {
		return errors.New("invalid worker stop identity")
	}
	return nil
}

// QUIESCENT is a durable proof that all work and export has stopped, not a
// receipt acknowledging delivery of the stop request.
type StopReceipt struct {
	Version          int     `json:"version"`
	Binding          Binding `json:"binding"`
	OperationID      string  `json:"operation_id"`
	PreviousRevision int64   `json:"previous_revision"`
	Revision         int64   `json:"revision"`
	State            string  `json:"state"`
	ErrorCode        string  `json:"error_code,omitempty"`
}

func (r StopReceipt) ValidateFor(q StopRequest) error {
	if q.Validate() != nil || r.Version != q.Version || r.Binding != q.Binding || r.OperationID != q.OperationID || r.PreviousRevision != q.PreviousRevision || r.Revision != q.Revision {
		return errors.New("worker stop receipt identity mismatch")
	}
	switch r.State {
	case StopQuiescent:
		if r.ErrorCode != "" {
			return errors.New("invalid quiescent receipt")
		}
	case StopUnknown, StopStopping:
		if r.ErrorCode != "" && r.ErrorCode != "outcome_unknown" && r.ErrorCode != "stop_failed" {
			return errors.New("invalid stop error")
		}
	default:
		return errors.New("invalid worker stop state")
	}
	return nil
}
