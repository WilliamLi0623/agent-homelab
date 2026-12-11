package workerprotocol

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const Version = 1
const MaxTurnRevision int64 = 4096
const MaxControlBody = 1 << 20
const MaxMetadata = 16 << 10
const MaxBundleSize int64 = 64 << 20
const (
	Waiting   = "WAITING"
	Running   = "RUNNING"
	Succeeded = "SUCCEEDED"
	Failed    = "FAILED"
	Cancelled = "CANCELLED"
	Unknown   = "UNKNOWN"
)

var ErrProtocol = errors.New("worker protocol invalid")

type Spec struct {
	Version             int      `json:"version"`
	TaskID              string   `json:"task_id"`
	AttemptID           string   `json:"attempt_id"`
	Repository          string   `json:"repository"`
	RepositoryIdentity  string   `json:"repository_identity"`
	RequestedRef        string   `json:"requested_ref"`
	CanonicalRef        string   `json:"canonical_ref"`
	BaseCommit          string   `json:"base_commit"`
	ObjectFormat        string   `json:"object_format"`
	Branch              string   `json:"branch"`
	ValidationCommand   []string `json:"validation_command"`
	InitialPromptSHA256 string   `json:"initial_prompt_sha256"`
	RouteSHA256         string   `json:"route_sha256"`
}
type Binding struct {
	TaskID     string `json:"task_id"`
	AttemptID  string `json:"attempt_id"`
	SpecSHA256 string `json:"spec_sha256"`
	KeyID      string `json:"key_id"`
	JobUID     string `json:"job_uid"`
	PodUID     string `json:"pod_uid"`
}
type TurnRequest struct {
	Version     int     `json:"version"`
	Binding     Binding `json:"binding"`
	Spec        Spec    `json:"spec"`
	OperationID string  `json:"operation_id"`
	Revision    int64   `json:"revision"`
	Prompt      string  `json:"prompt"`
}
type TurnReceipt struct {
	Version            int     `json:"version"`
	Binding            Binding `json:"binding"`
	OperationID        string  `json:"operation_id"`
	Revision           int64   `json:"revision"`
	State              string  `json:"state"`
	ThreadID           string  `json:"thread_id,omitempty"`
	CommitSHA          string  `json:"commit_sha,omitempty"`
	ValidationExitCode *int    `json:"validation_exit_code,omitempty"`
	ErrorCode          string  `json:"error_code,omitempty"`
	// ErrorDetail is optional: receipts from an agentd without it remain valid.
	// When present it must be an enumerated setup detail (see setup_detail.go).
	ErrorDetail string `json:"error_detail,omitempty"`
}
type SealRequest struct {
	Version     int     `json:"version"`
	Binding     Binding `json:"binding"`
	OperationID string  `json:"operation_id"`
	Revision    int64   `json:"revision"`
	TurnID      string  `json:"turn_id"`
}
type Artifact struct {
	Base         string `json:"base"`
	Result       string `json:"result"`
	ObjectFormat string `json:"object_format"`
	Ref          string `json:"ref"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
}
type SealedResult struct {
	Version            int      `json:"version"`
	Binding            Binding  `json:"binding"`
	Revision           int64    `json:"revision"`
	TurnID             string   `json:"turn_id"`
	SealID             string   `json:"seal_id"`
	State              string   `json:"state"`
	ValidationExitCode int      `json:"validation_exit_code"`
	ValidationSHA256   string   `json:"validation_sha256"`
	Artifact           Artifact `json:"artifact"`
}

func Hash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func ValidID(v string) bool {
	if len(v) < 1 || len(v) > 128 {
		return false
	}
	for i, c := range []byte(v) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || i > 0 && (c == '-' || c == '_' || c == '.')) {
			return false
		}
	}
	return true
}
func ValidRepositoryIdentity(v string) bool {
	return strings.HasPrefix(v, "sha256:") && ValidDigest(strings.TrimPrefix(v, "sha256:"))
}
func ValidDigest(v string) bool { return validHex(v, 64) }
func validHex(v string, n int) bool {
	if len(v) != n {
		return false
	}
	for _, c := range v {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
func ValidObjectID(v, format string) bool {
	if format == "sha1" {
		return validHex(v, 40)
	}
	return format == "sha256" && validHex(v, 64)
}
func boundedText(v string, n int) bool {
	return v != "" && len(v) <= n && v == strings.TrimSpace(v) && !strings.ContainsAny(v, "\x00\r\n")
}
func ExpectedBranch(task, attempt string) string { return "refs/heads/codex/" + task + "/" + attempt }
func (s Spec) Validate() error {
	if s.Version != Version || !ValidID(s.TaskID) || !ValidID(s.AttemptID) || len(s.TaskID) > 63 || len(s.AttemptID) > 63 || !boundedText(s.Repository, 1024) || !ValidRepositoryIdentity(s.RepositoryIdentity) || !boundedText(s.RequestedRef, 1024) || !boundedText(s.CanonicalRef, 1024) || !ValidObjectID(s.BaseCommit, s.ObjectFormat) || s.Branch != ExpectedBranch(s.TaskID, s.AttemptID) || !validBranch(s.Branch) || strings.Contains(s.Branch, ".lock") || !ValidDigest(s.InitialPromptSHA256) || !ValidDigest(s.RouteSHA256) {
		return ErrProtocol
	}
	if len(s.ValidationCommand) == 0 || len(s.ValidationCommand) > 64 {
		return ErrProtocol
	}
	total := 0
	for _, arg := range s.ValidationCommand {
		if strings.TrimSpace(arg) == "" || strings.ContainsRune(arg, 0) || len(arg) > 4096 {
			return ErrProtocol
		}
		total += len(arg)
	}
	if total > MaxMetadata {
		return ErrProtocol
	}
	return nil
}
func (s Spec) Digest() (string, error) {
	if s.Validate() != nil {
		return "", ErrProtocol
	}
	b, err := json.Marshal(s)
	if err != nil || len(b) > MaxMetadata {
		return "", ErrProtocol
	}
	return Hash(b), nil
}
func (s Spec) ValidationDigest() string { b, _ := json.Marshal(s.ValidationCommand); return Hash(b) }

// Internal wire envelopes have one exact canonical encoding. This rejects
// duplicate/case-folded/escaped member aliases as well as trailing values.
func DecodeCanonical(b []byte, out any) error {
	if len(b) == 0 || len(b) > MaxControlBody {
		return ErrProtocol
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(out) != nil {
		return ErrProtocol
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return ErrProtocol
	}
	canonical, err := json.Marshal(out)
	if err != nil || !bytes.Equal(canonical, b) {
		return ErrProtocol
	}
	return nil
}
func (b Binding) Validate() error {
	if !ValidID(b.TaskID) || !ValidID(b.AttemptID) || !ValidDigest(b.SpecSHA256) || !ValidID(b.KeyID) || !ValidID(b.JobUID) || !ValidID(b.PodUID) {
		return ErrProtocol
	}
	return nil
}
func (b Binding) MatchesSpec(s Spec) bool {
	d, e := s.Digest()
	return e == nil && b.Validate() == nil && b.TaskID == s.TaskID && b.AttemptID == s.AttemptID && b.SpecSHA256 == d
}
func (a Artifact) Validate() error {
	if !ValidObjectID(a.Base, a.ObjectFormat) || !ValidObjectID(a.Result, a.ObjectFormat) || !ValidDigest(a.SHA256) || a.Size <= 0 || a.Size > MaxBundleSize || !validBranch(a.Ref) {
		return ErrProtocol
	}
	return nil
}
func validBranch(ref string) bool {
	if !strings.HasPrefix(ref, "refs/heads/") || len(ref) > 256 || strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if !ValidID(part) || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
func (r TurnRequest) Validate() error {
	if r.Version != Version || !r.Binding.MatchesSpec(r.Spec) || !ValidID(r.OperationID) || r.Revision < 1 || r.Revision > MaxTurnRevision || strings.TrimSpace(r.Prompt) == "" || strings.ContainsRune(r.Prompt, 0) || len(r.Prompt) > MaxControlBody {
		return ErrProtocol
	}
	if r.Revision == 1 && Hash([]byte(r.Prompt)) != r.Spec.InitialPromptSHA256 {
		return ErrProtocol
	}
	b, e := json.Marshal(r)
	if e != nil || len(b) > MaxControlBody {
		return ErrProtocol
	}
	return nil
}
func (r TurnRequest) Digest() (string, error) {
	if r.Validate() != nil {
		return "", ErrProtocol
	}
	b, _ := json.Marshal(r)
	return Hash(b), nil
}
func (r TurnReceipt) ValidateFor(b Binding, revision int64, op string) error {
	if r.Version != Version || r.Binding != b || b.Validate() != nil || r.Revision != revision || revision < 1 || revision > MaxTurnRevision || r.OperationID != op || !ValidID(op) {
		return ErrProtocol
	}
	switch r.State {
	case Waiting, Running, Unknown:
		if r.CommitSHA != "" || r.ValidationExitCode != nil {
			return ErrProtocol
		}
	case Succeeded:
		if r.ThreadID == "" || r.ValidationExitCode == nil || *r.ValidationExitCode != 0 || (!validHex(r.CommitSHA, 40) && !validHex(r.CommitSHA, 64)) || r.ErrorCode != "" {
			return ErrProtocol
		}
	case Failed, Cancelled:
		if r.CommitSHA != "" {
			return ErrProtocol
		}
	default:
		return ErrProtocol
	}
	switch r.ErrorCode {
	case "", "setup_failed", "execution_failed", "validation_failed", "cancelled", "outcome_unknown":
	default:
		return ErrProtocol
	}
	if len(r.ThreadID) > 256 || strings.ContainsAny(r.ThreadID, "\x00\r\n") || len(r.ErrorCode) > 64 || strings.ContainsAny(r.ErrorCode, "\x00\r\n") {
		return ErrProtocol
	}
	if r.ErrorDetail != "" && (r.State != Failed || r.ErrorCode != "setup_failed" || !ValidSetupDetail(r.ErrorDetail)) {
		return ErrProtocol
	}
	return nil
}
func (r SealRequest) Validate() error {
	if r.Version != Version || r.Binding.Validate() != nil || r.Revision < 1 || r.Revision > MaxTurnRevision || !ValidID(r.OperationID) || !ValidID(r.TurnID) {
		return ErrProtocol
	}
	return nil
}

// ValidateFor accepts success only for the exact requested seal and turn.
func (r SealedResult) ValidateFor(s Spec, request SealRequest) error {
	if request.Validate() != nil || r.Version != Version || !request.Binding.MatchesSpec(s) || r.Binding != request.Binding || r.Revision != request.Revision || r.TurnID != request.TurnID || r.SealID != request.OperationID || r.State != Succeeded || r.ValidationExitCode != 0 || r.ValidationSHA256 != s.ValidationDigest() || r.Artifact.Validate() != nil || r.Artifact.Base != s.BaseCommit || r.Artifact.ObjectFormat != s.ObjectFormat || r.Artifact.Ref != s.Branch {
		return ErrProtocol
	}
	return nil
}

// Health proves that the exact idle control endpoint, rather than a legacy
// unauthenticated health handler, is ready for a separately authorized start.
type Health struct {
	Version int     `json:"version"`
	Binding Binding `json:"binding"`
	Status  string  `json:"status"`
}

func (h Health) ValidateFor(b Binding) error {
	if h.Version != Version || h.Binding != b || b.Validate() != nil || h.Status != "ok" {
		return ErrProtocol
	}
	return nil
}

// ValidateInitialEnvelopeBudget reserves the largest admitted future operation
// and platform identifiers, including JSON escaping, before immutable pinning.
func ValidateInitialEnvelopeBudget(s Spec, prompt, keyID string) error {
	digest, err := s.Digest()
	if err != nil || Hash([]byte(prompt)) != s.InitialPromptSHA256 {
		return ErrProtocol
	}
	worst := strings.Repeat("x", 128)
	request := TurnRequest{Version: Version, Spec: s, Binding: Binding{TaskID: s.TaskID, AttemptID: s.AttemptID, SpecSHA256: digest, KeyID: keyID, JobUID: worst, PodUID: worst}, OperationID: worst, Revision: MaxTurnRevision, Prompt: prompt}
	return request.Validate()
}
