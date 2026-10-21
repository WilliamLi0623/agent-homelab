package runcontract

import (
	"crypto/sha256"
	"encoding/hex"
)

// Budget is selected by deployment configuration, never by the scheduler's
// tool arguments. These bounds are protocol ceilings, not a live budget policy.
// FileSizeBytes limits each regular file written by the harness and descendants;
// it is not aggregate disk, memory or CPU isolation.
type Budget struct {
	RuntimeSeconds int64 `json:"runtime_seconds"`
	FileSizeBytes  int64 `json:"file_size_bytes"`
}

const MaxRuntimeSeconds = 86400
const MinFileSizeBytes = 1 << 20
const MaxFileSizeBytes = 1 << 30

func (b Budget) Validate() error {
	if b.RuntimeSeconds < 1 || b.RuntimeSeconds > MaxRuntimeSeconds ||
		b.FileSizeBytes < MinFileSizeBytes || b.FileSizeBytes > MaxFileSizeBytes {
		return ErrInvalid
	}
	return nil
}

// CancellationReceipt is the sole cancellation identity for this immutable run.
// It attests durable intent only; terminal acknowledgement also needs quiescence.
func (r Request) CancellationReceipt() string {
	h := sha256.Sum256([]byte(r.Hash() + ":cancel"))
	return hex.EncodeToString(h[:])
}
