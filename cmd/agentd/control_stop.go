package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/workerartifact"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

const workerStopTimeout = 15 * time.Second

func stopReceipt(q wp.StopRequest, state string) wp.StopReceipt {
	r := wp.StopReceipt{Version: q.Version, Binding: q.Binding, OperationID: q.OperationID, PreviousRevision: q.PreviousRevision, Revision: q.Revision, State: state}
	if state == wp.StopUnknown {
		r.ErrorCode = "outcome_unknown"
	}
	return r
}
func (c *controlServer) writeStop(w http.ResponseWriter) {
	code := http.StatusOK
	if c.stopReceipt.State == wp.StopStopping {
		code = http.StatusAccepted
	}
	writeJSON(w, code, c.stopReceipt)
}
func (c *controlServer) stop(w http.ResponseWriter, q wp.StopRequest) {
	c.mu.Lock()
	if c.stopRequest != nil {
		if *c.stopRequest != q {
			c.mu.Unlock()
			writeHTTPError(w, 409, "stop identity conflict")
			return
		}
		c.writeStop(w)
		c.mu.Unlock()
		return
	}
	if (c.binding.JobUID != "" && q.Binding != c.binding) || (c.latest != nil && q.PreviousRevision < c.latest.receipt.Revision) {
		c.mu.Unlock()
		writeHTTPError(w, 409, "stop revision conflict")
		return
	}
	// Install the fence under the same mutex as every turn/seal admission. The
	// immutable file must be durable before any cancellation side effect.
	c.stopRequest = &q
	c.stopReceipt = stopReceipt(q, wp.StopUnknown)
	c.binding = q.Binding
	if c.store.Create("cancel.intent", encodeControl(q)) != nil {
		c.recovered = true
		c.mu.Unlock()
		writeHTTPError(w, 503, "stop journal unavailable")
		return
	}
	c.stopReceipt = stopReceipt(q, wp.StopStopping)
	accepted := c.stopReceipt
	c.mu.Unlock()
	go c.runStop(q)
	// Start the bounded operation before writing to a possibly disconnected
	// or slow HTTP client; a client cannot prevent an accepted stop from running.
	writeJSON(w, http.StatusAccepted, accepted)
}
func (c *controlServer) runStop(q wp.StopRequest) {
	timeout := c.cfg.stopTimeout
	if timeout <= 0 {
		timeout = workerStopTimeout
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), timeout)
	defer cancel()
	c.cancelWork()
	done := make(chan struct{})
	go func() {
		c.active.Wait() // includes setup, tool Run, validation/commit and export
		c.mu.Lock()
		backend := c.backend
		c.mu.Unlock()
		if backend != nil {
			_ = backend.Close()
		}
		close(done)
	}()
	state := wp.StopUnknown
	// Close() alone, or the absence of a backend, is never a process-domain
	// witness. Production injects a guarded Linux PID-namespace monitor.
	if c.cfg.quiesce != nil && c.cfg.quiesce(ctx, done) == nil {
		select {
		case <-done:
			state = wp.StopQuiescent
		default:
		}
	}
	receipt := stopReceipt(q, state)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.store.Create("cancel.receipt", encodeControl(receipt)) != nil {
		receipt = stopReceipt(q, wp.StopUnknown)
		c.recovered = true
	}
	c.stopReceipt = receipt
}
func (c *controlServer) recoverStop() error {
	raw, err := c.store.Read("cancel.intent", wp.MaxMetadata)
	if errors.Is(err, workerartifact.ErrMissing) {
		for _, name := range []string{"cancel.receipt", "cancel.receipt.pending"} {
			if _, err := c.store.Read(name, wp.MaxMetadata); !errors.Is(err, workerartifact.ErrMissing) {
				return errControl
			}
		}
		return nil
	}
	var q wp.StopRequest
	if err != nil || wp.DecodeCanonical(raw, &q) != nil || q.Validate() != nil || !c.bindingOK(q.Binding) || (c.binding.JobUID != "" && q.Binding != c.binding) || (c.latest != nil && q.PreviousRevision < c.latest.receipt.Revision) {
		return errControl
	}
	c.stopRequest = &q
	c.binding = q.Binding
	c.stopReceipt = stopReceipt(q, wp.StopUnknown)
	c.recovered = true
	raw, err = c.store.Read("cancel.receipt", wp.MaxMetadata)
	if errors.Is(err, workerartifact.ErrMissing) {
		return nil
	}
	if _, pendingErr := c.store.Read("cancel.receipt.pending", wp.MaxMetadata); !errors.Is(pendingErr, workerartifact.ErrMissing) {
		return errControl
	}
	var receipt wp.StopReceipt
	if err != nil || wp.DecodeCanonical(raw, &receipt) != nil || receipt.ValidateFor(q) != nil || receipt.State == wp.StopStopping {
		return errControl
	}
	c.stopReceipt = receipt
	// Recovery is read-only. A missing receipt never schedules another stop.
	return nil
}
