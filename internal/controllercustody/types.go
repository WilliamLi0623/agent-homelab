// Package controllercustody retains and independently verifies legacy worker
// results. A receipt is a locator; only successful local readback proves custody.
package controllercustody

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"math"
	"os"
	"time"
)

var ErrCustody = errors.New("controller result custody unverified")

// stateError is a typed custody outcome. Each one also matches ErrCustody, so
// callers that only test for an unverified result keep their behaviour.
type stateError struct {
	text     string
	notExist bool
}

func (e *stateError) Error() string { return e.text }
func (e *stateError) Is(target error) bool {
	return target == ErrCustody || (e.notExist && target == os.ErrNotExist)
}

// ErrIncomplete reports that no verified bytes of the sealed result exist yet:
// the key is empty, holds only an unpublished intent, or holds no bundle bytes
// matching the sealed digest. It matches os.ErrNotExist so that the Controller
// transfers again; Retain then resumes the same key for the same sealed result.
var ErrIncomplete error = &stateError{text: "controller result custody incomplete: no verified bundle is retained yet", notExist: true}

// ErrResultInvalid is terminal for one sealed result: the retained bytes match
// the sealed size and SHA-256 but fail local structural or Git semantic
// verification. It is never returned for a deadline, signal, I/O error or bytes
// that do not match the digest, and it never marks custody complete.
var ErrResultInvalid error = &stateError{text: "sealed result bundle matches its digest but fails verification"}

// Limits bound reservations, pack expansion and operation time independently.
// Expanded bytes are the sum of object/result sizes, not a process-memory claim.
//
// Quota accounting: every live key (custody not yet settled by a published,
// verified receipt, including failed and interrupted ones) holds one worst-case
// reservation, and live reservations never exceed QuotaBytes. A settled key, or
// a preserved interrupted-import archive, is charged its actual bytes instead.
// A new key is admitted only while live reservations plus settled bytes stay
// within QuotaBytes+RetainedQuotaBytes, so disk use never exceeds that sum.
// Nothing is ever deleted automatically: once the retained total is used up,
// new results are refused until an operator removes custody under a separate,
// explicitly approved procedure. RetainedQuotaBytes 0 shares QuotaBytes.
type Limits struct {
	QuotaBytes         int64
	RetainedQuotaBytes int64
	MaxExpandedBytes   int64
	MaxObjects         uint32
	Timeout            time.Duration
}

// Receipt is a legacy Controller receipt; it is not a native worker receipt.
// Reference is a deterministic locator, not a signature or remote attestation.
type Receipt struct {
	Version    int                         `json:"version"`
	Reference  string                      `json:"reference"`
	SpecSHA256 string                      `json:"spec_sha256"`
	Revision   int64                       `json:"revision"`
	Sealed     workerprotocol.SealedResult `json:"sealed"`
}

func (r Receipt) reference() string {
	r.Reference = ""
	data, _ := json.Marshal(r)
	sum := sha256.Sum256(data)
	return "lc-" + hex.EncodeToString(sum[:])
}

// sealRequestOf names the seal request a retained result answers. Custody is
// keyed by spec and revision only; it does not own the seal and turn operation
// identity. The Controller store binds those to the durable seal request before
// it retains or reads custody, so here they are taken from the sealed result.
func sealRequestOf(binding workerprotocol.Binding, revision int64, sealed workerprotocol.SealedResult) workerprotocol.SealRequest {
	return workerprotocol.SealRequest{Version: workerprotocol.Version, Binding: binding, Revision: revision, TurnID: sealed.TurnID, OperationID: sealed.SealID}
}
func (r Receipt) ValidateFor(spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64) error {
	digest, err := spec.Digest()
	if err != nil || r.Version != 1 || r.SpecSHA256 != digest || r.Revision != revision || r.Reference != r.reference() || r.Sealed.ValidateFor(spec, sealRequestOf(binding, revision, r.Sealed)) != nil {
		return ErrCustody
	}
	return nil
}

func limitsFor(values []Limits) (Limits, error) {
	if len(values) > 1 {
		return Limits{}, ErrCustody
	}
	var l Limits
	if len(values) == 1 {
		l = values[0]
	}
	if l.QuotaBytes == 0 {
		l.QuotaBytes = 1 << 30
	}
	if l.MaxExpandedBytes == 0 {
		l.MaxExpandedBytes = 256 << 20
	}
	if l.MaxObjects == 0 {
		l.MaxObjects = 65536
	}
	if l.Timeout == 0 {
		l.Timeout = 60 * time.Second
	}
	if l.QuotaBytes < 1 || l.RetainedQuotaBytes < 0 || l.RetainedQuotaBytes > math.MaxInt64-l.QuotaBytes || l.MaxExpandedBytes < 1 || l.MaxExpandedBytes > 1<<30 || l.MaxObjects > 1<<20 || l.Timeout < 0 || l.Timeout > 2*time.Minute {
		return Limits{}, ErrCustody
	}
	return l, nil
}
func reservation(l Limits) int64 {
	return 2*workerprotocol.MaxBundleSize + l.MaxExpandedBytes + int64(l.MaxObjects)*64 + (1 << 20)
}
func digestBytes(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
func exactHex(value string, n int) bool {
	if len(value) != n {
		return false
	}
	for _, c := range value {
		if (c < 'a' || c > 'f') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}
func validArtifact(a workerprotocol.Artifact) bool {
	return a.Validate() == nil
}

// AttemptDiff holds a bounded read-only summary and patch between an attempt's
// pinned base commit and its custody-verified result commit.
type AttemptDiff struct {
	Branch     string `json:"branch"`
	BaseCommit string `json:"base_commit"`
	CommitSHA  string `json:"commit_sha"`
	Stat       string `json:"stat"`
	Diff       string `json:"diff"`
	Truncated  bool   `json:"truncated,omitempty"`
}
