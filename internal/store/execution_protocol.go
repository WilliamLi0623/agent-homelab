package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"strings"
)

var ErrExecutionProtocol = errors.New("execution protocol state invalid or unavailable")
var ErrExecutionProtocolConflict = errors.New("execution protocol identity or revision conflicts")
var ErrExecutionProtocolNotFound = errors.New("execution protocol record not found")

const ExecutionOperationSeal = "SEAL"

type ExecutionInput struct {
	Spec             workerprotocol.Spec
	Binding          workerprotocol.Binding
	InitialPrompt    string
	VerifierSHA256   string
	JobID            string
	PodName          string
	Revision         int64
	SealID           string
	SealState        string
	CancelRequested  bool
	CancellationID   string
	CustodyReference string
	Sealed           *workerprotocol.SealedResult
}
type ExecutionTurn struct {
	Request workerprotocol.TurnRequest
	State   string
	Receipt *workerprotocol.TurnReceipt
}
type ExecutionCancellation struct {
	OperationID      string
	PreviousRevision int64
	Revision         int64
	Binding          workerprotocol.Binding
}

type protocolQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readExecutionInput(ctx context.Context, q protocolQuery, task, attempt string) (ExecutionInput, error) {
	var r ExecutionInput
	var spec, sha, key, jobUID, podUID, sealed string
	var cancelled int
	err := q.QueryRowContext(ctx, `SELECT spec_json,spec_sha256,key_id,verifier_sha256,initial_prompt,job_id,job_uid,pod_name,pod_uid,revision,seal_id,seal_state,cancel_requested,cancellation_id,custody_ref,sealed_json FROM execution_inputs WHERE task_id=? AND attempt_id=?`, task, attempt).Scan(&spec, &sha, &key, &r.VerifierSHA256, &r.InitialPrompt, &r.JobID, &jobUID, &r.PodName, &podUID, &r.Revision, &r.SealID, &r.SealState, &cancelled, &r.CancellationID, &r.CustodyReference, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrExecutionProtocolNotFound
	}
	if err != nil || workerprotocol.DecodeCanonical([]byte(spec), &r.Spec) != nil {
		return r, ErrExecutionProtocol
	}
	digest, e := r.Spec.Digest()
	if e != nil || digest != sha || r.Spec.TaskID != task || r.Spec.AttemptID != attempt || workerprotocol.Hash([]byte(r.InitialPrompt)) != r.Spec.InitialPromptSHA256 || !workerprotocol.ValidID(key) || !workerprotocol.ValidDigest(r.VerifierSHA256) {
		return ExecutionInput{}, ErrExecutionProtocol
	}
	r.Binding = workerprotocol.Binding{TaskID: task, AttemptID: attempt, SpecSHA256: sha, KeyID: key, JobUID: jobUID, PodUID: podUID}
	r.CancelRequested = cancelled != 0
	if sealed != "" {
		var v workerprotocol.SealedResult
		if workerprotocol.DecodeCanonical([]byte(sealed), &v) != nil {
			return ExecutionInput{}, ErrExecutionProtocol
		}
		request, e := expectedSealRequest(ctx, q, r, v.Revision)
		if e != nil || v.ValidateFor(r.Spec, request) != nil {
			return ExecutionInput{}, ErrExecutionProtocol
		}
		r.Sealed = &v
	}
	if r.CustodyReference != "" && !executionCustodyMatches(r, r.CustodyReference) {
		return ExecutionInput{}, ErrExecutionProtocol
	}
	return r, nil
}

// expectedSealRequest rebuilds the durable seal request that a sealed result
// must answer: the pinned seal operation and the turn recorded at revision.
func expectedSealRequest(ctx context.Context, q protocolQuery, in ExecutionInput, revision int64) (workerprotocol.SealRequest, error) {
	turn, err := readExecutionTurn(ctx, q, in.Binding.TaskID, in.Binding.AttemptID, revision)
	if err != nil {
		return workerprotocol.SealRequest{}, ErrExecutionProtocol
	}
	return workerprotocol.SealRequest{Version: workerprotocol.Version, Binding: in.Binding, Revision: revision, TurnID: turn.Request.OperationID, OperationID: in.SealID}, nil
}

// A locator binds the exact seal, but never substitutes for filesystem readback.
func executionCustodyMatches(in ExecutionInput, reference string) bool {
	if in.Sealed == nil {
		return false
	}
	r := controllercustody.Receipt{Version: 1, Reference: reference, SpecSHA256: in.Binding.SpecSHA256, Revision: in.Sealed.Revision, Sealed: *in.Sealed}
	return r.ValidateFor(in.Spec, in.Binding, in.Sealed.Revision) == nil
}
func (s *Store) GetExecutionInput(ctx context.Context, task, attempt string) (ExecutionInput, error) {
	return readExecutionInput(ctx, s.db, task, attempt)
}

// protocolActive admits a fresh protocol effect (pin, turn, seal).
func protocolActive(ctx context.Context, q protocolQuery, task, attempt string) error {
	if err := protocolSettleable(ctx, q, task, attempt); err != nil {
		return err
	}
	return checkAttemptNotUnknown(ctx, q, task, attempt)
}

// protocolSettleable admits only evidence for an operation already issued
// (turn/seal receipts, custody) and the cancellation stop request. It does not
// refuse an UNKNOWN attempt: evidence-only recovery stays available.
func protocolSettleable(ctx context.Context, q protocolQuery, task, attempt string) error {
	if err := checkExecutionEvidence(ctx, q, task, attempt); err != nil {
		return err
	}
	var state string
	if err := q.QueryRowContext(ctx, `SELECT t.state FROM tasks t JOIN task_attempts a ON a.task_id=t.id WHERE t.id=? AND a.id=?`, task, attempt).Scan(&state); err != nil {
		return ErrExecutionProtocol
	}
	if state == "SUCCEEDED" || state == "FAILED" || state == "BLOCKED" || state == "CANCELLED" {
		return ErrExecutionProtocolConflict
	}
	var released int
	if err := q.QueryRowContext(ctx, `SELECT (EXISTS(SELECT 1 FROM execution_handles WHERE attempt_id=? AND state='RELEASED') OR EXISTS(SELECT 1 FROM release_progress WHERE task_id=? AND attempt_id=? AND step='DONE' AND state='COMPLETED'))`, attempt, task, attempt).Scan(&released); err != nil {
		return ErrExecutionProtocol
	}
	if released != 0 {
		return ErrExecutionReleased
	}
	return nil
}

const protocolHandleSQL = `SELECT id,attempt_id,external_id,state,op_id,op_kind FROM execution_handles WHERE attempt_id=?`

func protocolHandle(ctx context.Context, q protocolQuery, attempt string) (ExecutionHandle, error) {
	var h ExecutionHandle
	err := q.QueryRowContext(ctx, protocolHandleSQL, attempt).Scan(&h.ID, &h.AttemptID, &h.ExternalID, &h.State, &h.OperationID, &h.OperationKind)
	if err != nil {
		return h, ErrExecutionProtocol
	}
	return h, nil
}

// Called while the immediate writer is held: a collision inserted after an
// external-ID lookup cannot authorize a turn or seal for a selected row.
func unambiguousProtocolHandle(ctx context.Context, q protocolQuery, h ExecutionHandle) error {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM execution_handles WHERE external_id=?`, h.ExternalID).Scan(&count); err != nil {
		return err
	}
	if count != 1 {
		return ErrExecutionHandleConflict
	}
	return nil
}

func (s *Store) PinExecutionInput(ctx context.Context, spec workerprotocol.Spec, prompt, key, verifier string) (ExecutionInput, bool, error) {
	digest, err := spec.Digest()
	if err != nil || workerprotocol.ValidateInitialEnvelopeBudget(spec, prompt, key) != nil || !workerprotocol.ValidID(key) || !workerprotocol.ValidDigest(verifier) || workerprotocol.Hash([]byte(prompt)) != spec.InitialPromptSHA256 || len(prompt) > workerprotocol.MaxControlBody {
		return ExecutionInput{}, false, ErrExecutionProtocol
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionInput{}, false, err
	}
	defer finish(false)
	if err = protocolActive(ctx, c, spec.TaskID, spec.AttemptID); err != nil {
		return ExecutionInput{}, false, err
	}
	old, e := readExecutionInput(ctx, c, spec.TaskID, spec.AttemptID)
	if e == nil {
		d, _ := old.Spec.Digest()
		if d != digest || old.InitialPrompt != prompt || old.Binding.KeyID != key || old.VerifierSHA256 != verifier {
			return ExecutionInput{}, false, ErrExecutionProtocolConflict
		}
		return old, false, nil
	}
	if !errors.Is(e, ErrExecutionProtocolNotFound) {
		return ExecutionInput{}, false, e
	}
	var repository, base, branch, command string
	var handles int
	if c.QueryRowContext(ctx, `SELECT repository_id,base_ref FROM tasks WHERE id=?`, spec.TaskID).Scan(&repository, &base) != nil || repository != spec.Repository || base != spec.RequestedRef {
		return ExecutionInput{}, false, ErrExecutionProtocolConflict
	}
	if c.QueryRowContext(ctx, `SELECT branch,validation_command_json FROM attempt_execution_specs WHERE task_id=? AND attempt_id=?`, spec.TaskID, spec.AttemptID).Scan(&branch, &command) != nil {
		return ExecutionInput{}, false, ErrExecutionProtocol
	}
	argv, _ := json.Marshal(spec.ValidationCommand)
	if branch != spec.Branch || command != string(argv) {
		return ExecutionInput{}, false, ErrExecutionProtocolConflict
	}
	if c.QueryRowContext(ctx, `SELECT count(*) FROM execution_handles WHERE attempt_id=?`, spec.AttemptID).Scan(&handles) != nil || handles != 0 {
		return ExecutionInput{}, false, ErrExecutionProtocolConflict
	}
	b, _ := json.Marshal(spec)
	if _, err = c.ExecContext(ctx, `INSERT INTO execution_inputs(task_id,attempt_id,spec_json,spec_sha256,key_id,verifier_sha256,initial_prompt) VALUES(?,?,?,?,?,?,?)`, spec.TaskID, spec.AttemptID, string(b), digest, key, verifier, prompt); err != nil {
		return ExecutionInput{}, false, ErrExecutionProtocol
	}
	got, err := readExecutionInput(ctx, c, spec.TaskID, spec.AttemptID)
	if err != nil {
		return got, false, err
	}
	if err = finish(true); err != nil {
		return ExecutionInput{}, false, err
	}
	return got, true, nil
}
func (s *Store) PinExecutionJob(ctx context.Context, task, attempt, jobID, jobUID string) (ExecutionInput, error) {
	return s.pinExecutionTarget(ctx, task, attempt, jobID, jobUID, "", "")
}
func (s *Store) PinExecutionTarget(ctx context.Context, task, attempt, jobID, jobUID, podName, podUID string) (ExecutionInput, error) {
	if !workerprotocol.ValidID(podName) || !workerprotocol.ValidID(podUID) {
		return ExecutionInput{}, ErrExecutionProtocol
	}
	return s.pinExecutionTarget(ctx, task, attempt, jobID, jobUID, podName, podUID)
}
func (s *Store) pinExecutionTarget(ctx context.Context, task, attempt, jobID, jobUID, podName, podUID string) (ExecutionInput, error) {
	if !workerprotocol.ValidID(jobID) || !workerprotocol.ValidID(jobUID) {
		return ExecutionInput{}, ErrExecutionProtocol
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionInput{}, err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return in, err
	}
	if (in.JobID != "" && (in.JobID != jobID || in.Binding.JobUID != jobUID)) || (in.PodName != "" && podName != "" && (in.PodName != podName || in.Binding.PodUID != podUID)) {
		return ExecutionInput{}, ErrExecutionProtocolConflict
	}
	var submitted int
	if c.QueryRowContext(ctx, `SELECT count(*) FROM execution_turns WHERE task_id=? AND attempt_id=?`, task, attempt).Scan(&submitted) != nil {
		return in, ErrExecutionProtocol
	}
	if submitted != 0 {
		if in.JobID == jobID && in.Binding.JobUID == jobUID && (podName == "" || in.PodName == podName && in.Binding.PodUID == podUID) {
			return in, nil
		}
		return ExecutionInput{}, ErrExecutionProtocolConflict
	}
	h, err := protocolHandle(ctx, c, attempt)
	if err != nil {
		return in, err
	}
	if h.State == ExecutionHandleReleased {
		return in, ErrExecutionReleased
	}
	if h.Unresolved() && h.OperationKind != ExecutionOperationCreate {
		return in, ErrExecutionOperationInFlight
	}
	if h.ExternalID != jobID && h.OperationKind != ExecutionOperationCreate {
		return in, ErrExecutionProtocolConflict
	}
	if podName == "" {
		podName, podUID = in.PodName, in.Binding.PodUID
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_inputs SET job_id=?,job_uid=?,pod_name=?,pod_uid=? WHERE task_id=? AND attempt_id=?`, jobID, jobUID, podName, podUID, task, attempt); err != nil {
		return ExecutionInput{}, ErrExecutionProtocolConflict
	}
	in, err = readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return in, err
	}
	return in, finish(true)
}
func readExecutionTurn(ctx context.Context, q protocolQuery, task, attempt string, revision int64) (ExecutionTurn, error) {
	var r ExecutionTurn
	var request, digest, receipt string
	err := q.QueryRowContext(ctx, `SELECT request_json,request_sha256,state,receipt_json FROM execution_turns WHERE task_id=? AND attempt_id=? AND revision=?`, task, attempt, revision).Scan(&request, &digest, &r.State, &receipt)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrExecutionProtocolNotFound
	}
	if err != nil || workerprotocol.DecodeCanonical([]byte(request), &r.Request) != nil || r.Request.Validate() != nil {
		return r, ErrExecutionProtocol
	}
	got, _ := r.Request.Digest()
	if got != digest || r.Request.Binding.TaskID != task || r.Request.Binding.AttemptID != attempt || r.Request.Revision != revision {
		return ExecutionTurn{}, ErrExecutionProtocol
	}
	if receipt != "" {
		var v workerprotocol.TurnReceipt
		if workerprotocol.DecodeCanonical([]byte(receipt), &v) != nil || v.ValidateFor(r.Request.Binding, revision, r.Request.OperationID) != nil || v.State != r.State {
			return ExecutionTurn{}, ErrExecutionProtocol
		}
		r.Receipt = &v
	}
	return r, nil
}
func (s *Store) GetExecutionTurn(ctx context.Context, task, attempt string, revision int64) (ExecutionTurn, error) {
	return readExecutionTurn(ctx, s.db, task, attempt, revision)
}
func (s *Store) BeginInitialTurn(ctx context.Context, task, attempt string) (ExecutionTurn, bool, error) {
	return s.beginProtocolTurn(ctx, task, attempt, 0, "", true)
}
func (s *Store) BeginExecutionTurn(ctx context.Context, task, attempt string, expected int64, prompt string) (ExecutionTurn, error) {
	r, _, e := s.beginProtocolTurn(ctx, task, attempt, expected, prompt, false)
	return r, e
}
func (s *Store) beginProtocolTurn(ctx context.Context, task, attempt string, expected int64, prompt string, initial bool) (ExecutionTurn, bool, error) {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionTurn{}, false, err
	}
	defer finish(false)
	if err = protocolActive(ctx, c, task, attempt); err != nil {
		return ExecutionTurn{}, false, err
	}
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return ExecutionTurn{}, false, err
	}
	if in.CancelRequested || in.SealState != "OPEN" || in.Binding.Validate() != nil {
		return ExecutionTurn{}, false, ErrExecutionProtocolConflict
	}
	if initial && in.Revision > 0 {
		old, e := readExecutionTurn(ctx, c, task, attempt, 1)
		return old, false, e
	}
	if in.Revision != expected || expected < 0 || expected >= workerprotocol.MaxTurnRevision {
		return ExecutionTurn{}, false, ErrExecutionProtocolConflict
	}
	if !initial {
		prior, e := readExecutionTurn(ctx, c, task, attempt, expected)
		if e != nil || prior.State != workerprotocol.Succeeded {
			return ExecutionTurn{}, false, ErrExecutionProtocolConflict
		}
	} else {
		prompt = in.InitialPrompt
	}
	h, err := protocolHandle(ctx, c, attempt)
	if err != nil {
		return ExecutionTurn{}, false, err
	}
	if err := unambiguousProtocolHandle(ctx, c, h); err != nil {
		return ExecutionTurn{}, false, err
	}
	if h.Unresolved() || h.State == ExecutionHandleReleased || h.ExternalID != in.JobID {
		return ExecutionTurn{}, false, ErrExecutionOperationInFlight
	}
	req := workerprotocol.TurnRequest{Version: workerprotocol.Version, Binding: in.Binding, Spec: in.Spec, OperationID: newStoreID("turn"), Revision: expected + 1, Prompt: prompt}
	digest, err := req.Digest()
	if err != nil {
		return ExecutionTurn{}, false, ErrExecutionProtocol
	}
	raw, _ := json.Marshal(req)
	res, err := c.ExecContext(ctx, `UPDATE execution_handles SET state='UNKNOWN',op_id=?,op_kind='MESSAGE' WHERE id=? AND state=? AND op_id=''`, req.OperationID, h.ID, h.State)
	if err != nil {
		return ExecutionTurn{}, false, ErrExecutionProtocol
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ExecutionTurn{}, false, ErrExecutionHandleStale
	}
	if _, err = c.ExecContext(ctx, `INSERT INTO execution_turns(task_id,attempt_id,revision,operation_id,request_json,request_sha256,state) VALUES(?,?,?,?,?,?,'SUBMITTING')`, task, attempt, req.Revision, req.OperationID, string(raw), digest); err != nil {
		return ExecutionTurn{}, false, ErrExecutionProtocol
	}
	res, err = c.ExecContext(ctx, `UPDATE execution_inputs SET revision=? WHERE task_id=? AND attempt_id=? AND revision=? AND cancel_requested=0 AND seal_state='OPEN'`, req.Revision, task, attempt, expected)
	if err != nil {
		return ExecutionTurn{}, false, ErrExecutionProtocol
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ExecutionTurn{}, false, ErrExecutionProtocolConflict
	}
	if err = finish(true); err != nil {
		return ExecutionTurn{}, false, err
	}
	return ExecutionTurn{Request: req, State: "SUBMITTING"}, true, nil
}
func (s *Store) SettleExecutionTurn(ctx context.Context, r workerprotocol.TurnReceipt) error {
	if r.ValidateFor(r.Binding, r.Revision, r.OperationID) != nil {
		return ErrExecutionProtocol
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, r.Binding.TaskID, r.Binding.AttemptID)
	if err != nil {
		return err
	}
	if in.Revision != r.Revision || in.Binding != r.Binding || in.CancelRequested || in.SealState != "OPEN" {
		return ErrExecutionProtocolConflict
	}
	old, err := readExecutionTurn(ctx, c, r.Binding.TaskID, r.Binding.AttemptID, r.Revision)
	if err != nil || old.Request.OperationID != r.OperationID {
		return ErrExecutionProtocolConflict
	}
	raw, _ := json.Marshal(r)
	if old.Receipt != nil {
		prior, _ := json.Marshal(old.Receipt)
		if string(prior) == string(raw) {
			return nil
		}
		if old.State == workerprotocol.Succeeded || old.State == workerprotocol.Failed || old.State == workerprotocol.Cancelled {
			return ErrExecutionProtocolConflict
		}
	}
	if r.State == workerprotocol.Succeeded && !workerprotocol.ValidObjectID(r.CommitSHA, in.Spec.ObjectFormat) {
		return ErrExecutionProtocol
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_turns SET state=?,receipt_json=? WHERE attempt_id=? AND revision=? AND operation_id=?`, r.State, string(raw), r.Binding.AttemptID, r.Revision, r.OperationID); err != nil {
		return ErrExecutionProtocol
	}
	h, err := protocolHandle(ctx, c, r.Binding.AttemptID)
	if err != nil {
		return err
	}
	if h.State == ExecutionHandleReleased {
		return ErrExecutionReleased
	}
	if h.OperationID != "" && (h.OperationID != r.OperationID || h.OperationKind != ExecutionOperationMessage) {
		return ErrExecutionOperationInFlight
	}
	if r.State != workerprotocol.Unknown && h.OperationID == r.OperationID {
		if _, err = c.ExecContext(ctx, `UPDATE execution_handles SET state='RUNNING',op_id='',op_kind='' WHERE id=? AND op_id=? AND op_kind='MESSAGE'`, h.ID, r.OperationID); err != nil {
			return ErrExecutionProtocol
		}
	}
	return finish(true)
}
func (s *Store) BeginExecutionSeal(ctx context.Context, task, attempt string, expected int64) (workerprotocol.SealRequest, bool, error) {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return workerprotocol.SealRequest{}, false, err
	}
	defer finish(false)
	if err = protocolActive(ctx, c, task, attempt); err != nil {
		return workerprotocol.SealRequest{}, false, err
	}
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return workerprotocol.SealRequest{}, false, err
	}
	if in.CancelRequested || in.Revision != expected || expected < 1 {
		return workerprotocol.SealRequest{}, false, ErrExecutionProtocolConflict
	}
	turn, err := readExecutionTurn(ctx, c, task, attempt, expected)
	if err != nil || turn.State != workerprotocol.Succeeded || turn.Receipt == nil {
		return workerprotocol.SealRequest{}, false, ErrExecutionProtocolConflict
	}
	req := workerprotocol.SealRequest{Version: workerprotocol.Version, Binding: in.Binding, Revision: expected, TurnID: turn.Request.OperationID, OperationID: in.SealID}
	if in.SealID != "" {
		return req, false, nil
	}
	h, err := protocolHandle(ctx, c, attempt)
	if err != nil {
		return req, false, err
	}
	if err := unambiguousProtocolHandle(ctx, c, h); err != nil {
		return req, false, err
	}
	if h.Unresolved() || h.State == ExecutionHandleReleased {
		return req, false, ErrExecutionOperationInFlight
	}
	req.OperationID = newStoreID("seal")
	res, err := c.ExecContext(ctx, `UPDATE execution_handles SET state='UNKNOWN',op_id=?,op_kind='SEAL' WHERE id=? AND state=? AND op_id=''`, req.OperationID, h.ID, h.State)
	if err != nil {
		return req, false, ErrExecutionProtocol
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return req, false, ErrExecutionHandleStale
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_inputs SET seal_id=?,seal_state='SUBMITTING' WHERE attempt_id=? AND revision=? AND seal_id='' AND cancel_requested=0`, req.OperationID, attempt, expected); err != nil {
		return req, false, ErrExecutionProtocol
	}
	if err = finish(true); err != nil {
		return req, false, err
	}
	return req, true, nil
}
func (s *Store) SettleExecutionSeal(ctx context.Context, r workerprotocol.SealedResult) error {
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, r.Binding.TaskID, r.Binding.AttemptID)
	if err != nil {
		return err
	}
	if err = protocolSettleable(ctx, c, r.Binding.TaskID, r.Binding.AttemptID); err != nil {
		return err
	}
	if in.CancelRequested || in.Revision != r.Revision {
		return ErrExecutionProtocolConflict
	}
	request, err := expectedSealRequest(ctx, c, in, in.Revision)
	if err != nil || r.ValidateFor(in.Spec, request) != nil || in.SealID != r.SealID {
		return ErrExecutionProtocolConflict
	}
	turn, err := readExecutionTurn(ctx, c, r.Binding.TaskID, r.Binding.AttemptID, r.Revision)
	if err != nil || turn.State != workerprotocol.Succeeded || turn.Request.OperationID != r.TurnID || turn.Receipt == nil || turn.Receipt.CommitSHA != r.Artifact.Result {
		return ErrExecutionProtocolConflict
	}
	raw, _ := json.Marshal(r)
	if in.Sealed != nil {
		old, _ := json.Marshal(in.Sealed)
		if string(old) == string(raw) {
			return nil
		}
		return ErrExecutionProtocolConflict
	}
	h, err := protocolHandle(ctx, c, r.Binding.AttemptID)
	if err != nil {
		return err
	}
	if h.OperationID != r.SealID || h.OperationKind != ExecutionOperationSeal || h.State != ExecutionHandleUnknown {
		return ErrExecutionHandleStale
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_inputs SET sealed_json=?,seal_state='SEALED' WHERE attempt_id=? AND seal_id=? AND revision=? AND cancel_requested=0`, string(raw), r.Binding.AttemptID, r.SealID, r.Revision); err != nil {
		return ErrExecutionProtocol
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_handles SET state='RUNNING',op_id='',op_kind='' WHERE id=? AND op_id=? AND op_kind='SEAL'`, h.ID, r.SealID); err != nil {
		return ErrExecutionProtocol
	}
	return finish(true)
}
func (s *Store) RecordExecutionCustody(ctx context.Context, r workerprotocol.SealedResult, reference string) error {
	if !workerprotocol.ValidID(reference) {
		return ErrExecutionProtocol
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, r.Binding.TaskID, r.Binding.AttemptID)
	if err != nil {
		return err
	}
	raw, _ := json.Marshal(r)
	prior, _ := json.Marshal(in.Sealed)
	if in.CancelRequested || in.Revision != r.Revision {
		return ErrExecutionProtocolConflict
	}
	request, err := expectedSealRequest(ctx, c, in, in.Revision)
	if err != nil || r.ValidateFor(in.Spec, request) != nil || string(prior) != string(raw) || in.SealID != r.SealID || !executionCustodyMatches(in, reference) {
		return ErrExecutionProtocolConflict
	}
	if in.CustodyReference != "" {
		if in.CustodyReference == reference {
			return nil
		}
		return ErrExecutionProtocolConflict
	}
	if err = protocolSettleable(ctx, c, r.Binding.TaskID, r.Binding.AttemptID); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_inputs SET custody_ref=?,seal_state='CUSTODY_READY' WHERE attempt_id=? AND revision=? AND seal_id=? AND cancel_requested=0`, reference, r.Binding.AttemptID, r.Revision, r.SealID); err != nil {
		return ErrExecutionProtocol
	}
	return finish(true)
}
func (s *Store) RequestExecutionCancellation(ctx context.Context, task, attempt string, expected int64, id string) (ExecutionCancellation, error) {
	if !workerprotocol.ValidID(id) {
		return ExecutionCancellation{}, ErrExecutionProtocol
	}
	c, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return ExecutionCancellation{}, err
	}
	defer finish(false)
	in, err := readExecutionInput(ctx, c, task, attempt)
	if err != nil {
		return ExecutionCancellation{}, err
	}
	if in.CancelRequested {
		if in.CancellationID == id {
			return ExecutionCancellation{OperationID: id, PreviousRevision: in.Revision - 1, Revision: in.Revision, Binding: in.Binding}, nil
		}
		return ExecutionCancellation{}, ErrExecutionProtocolConflict
	}
	if err := rejectAdmittedCleanup(ctx, c, task, attempt); err != nil {
		return ExecutionCancellation{}, err
	}
	if in.Revision != expected || expected < 0 || expected >= 2147483647 {
		return ExecutionCancellation{}, ErrExecutionProtocolConflict
	}
	if err = protocolSettleable(ctx, c, task, attempt); err != nil {
		return ExecutionCancellation{}, err
	}
	if _, err = c.ExecContext(ctx, `UPDATE execution_inputs SET cancel_requested=1,cancellation_id=?,revision=revision+1 WHERE task_id=? AND attempt_id=? AND revision=? AND cancel_requested=0`, id, task, attempt, expected); err != nil {
		return ExecutionCancellation{}, ErrExecutionProtocol
	}
	if err = finish(true); err != nil {
		return ExecutionCancellation{}, err
	}
	return ExecutionCancellation{OperationID: id, PreviousRevision: expected, Revision: expected + 1, Binding: in.Binding}, nil
}

// ProtocolCommandMatches retains argv boundaries rather than comparing a joined display string.
func ProtocolCommandMatches(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return len(got) > 0
}
func protocolDisplayCommand(argv []string) string { return strings.Join(argv, " ") }
