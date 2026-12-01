// Package controllercustody retains and independently verifies legacy worker
// results. A receipt is a locator; only successful local readback proves custody.
package controllercustody

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"time"
)

var ErrCustody = errors.New("controller result custody unverified")

// Limits bound reservations, pack expansion and operation time independently.
// Expanded bytes are the sum of object/result sizes, not a process-memory claim.
type Limits struct {
	QuotaBytes       int64
	MaxExpandedBytes int64
	MaxObjects       uint32
	Timeout          time.Duration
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
	if l.QuotaBytes < 1 || l.MaxExpandedBytes < 1 || l.MaxExpandedBytes > 1<<30 || l.MaxObjects > 1<<20 || l.Timeout < 0 || l.Timeout > 2*time.Minute {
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
	size := 40
	if a.ObjectFormat == "sha256" {
		size = 64
	} else if a.ObjectFormat != "sha1" {
		return false
	}
	return exactHex(a.Base, size) && exactHex(a.Result, size) && exactHex(a.SHA256, 64) && a.Size > 0 && a.Size <= workerprotocol.MaxBundleSize && safeRef(a.Ref)
}
