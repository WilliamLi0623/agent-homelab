package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// TaskCancellationService owns the durable cancellation request. Acceptance is
// not proof of stopped execution; external effects run through the Controller's
// maintenance loop after the request identity has been recorded.
type TaskCancellationService interface {
	RequestCancellation(context.Context, string, store.CancellationRequest) (store.ExecutionMaintenance, error)
}

func (s *Server) EnableTaskCancellation(service TaskCancellationService) error {
	if service == nil {
		return errors.New("task cancellation service is required")
	}
	if s.canceller != nil {
		return errors.New("task cancellation service is already enabled")
	}
	s.canceller = service
	return nil
}
func (s *Server) cancelTask(w http.ResponseWriter, r *http.Request) {
	s.requestCancellation(w, r, true)
}
func (s *Server) createCancellation(w http.ResponseWriter, r *http.Request) {
	s.requestCancellation(w, r, false)
}

func (s *Server) requestCancellation(w http.ResponseWriter, r *http.Request, compatibility bool) {
	if s.canceller == nil && (!compatibility || s.requireRoute) {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "task cancellation is not configured"})
		return
	}
	var input store.CancellationRequest
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid cancellation request"})
			return
		}
	}
	body = bytes.TrimSpace(body)
	if len(body) != 0 {
		// Decode explicit keys too: Go's struct decoder otherwise accepts a
		// differently cased field name that an intermediary may interpret differently.
		var fields map[string]json.RawMessage
		if body[0] != '{' || jsonstrict.Check(body) != nil || json.Unmarshal(body, &fields) != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid cancellation request"})
			return
		}
		for key, value := range fields {
			if (key != "expected_attempt_id" && key != "idempotency_key") || bytes.Equal(value, []byte("null")) {
				writeJSON(w, 400, map[string]string{"error": "invalid cancellation request"})
				return
			}
		}
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&input) != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid cancellation request"})
			return
		}
	}
	if s.canceller == nil {
		// This archived in-memory seam cannot silently ignore identity-bound input.
		// Production requires the coordinator above, and the new endpoint has none
		// of this compatibility behavior.
		if input.ExpectedAttemptID != "" || input.IdempotencyKey != "" {
			writeJSON(w, 503, map[string]string{"error": "task cancellation is not configured"})
			return
		}
		if _, err := s.requireVisibleTask(w, r, r.PathValue("id"), false); err != nil {
			return
		}
		s.cancelLegacyTask(w, r)
		return
	}
	if _, err := s.requireVisibleTask(w, r, r.PathValue("id"), false); err != nil {
		return
	}
	cancellation, err := s.canceller.RequestCancellation(r.Context(), r.PathValue("id"), input)
	if errors.Is(err, store.ErrTaskNotFound) {
		writeJSON(w, 404, map[string]string{"error": "task not found"})
		return
	}
	if errors.Is(err, store.ErrCancellationConflict) || errors.Is(err, store.ErrExecutionProtocolConflict) || errors.Is(err, store.ErrCancellationRequested) {
		writeJSON(w, 409, map[string]string{"error": "cancellation identity conflicts or an explicit attempt is required"})
		return
	}
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "task cancellation is unavailable"})
		return
	}
	// The receipt is attributable to this request only through its recorded
	// key: a caller-supplied key must be the one the Controller recorded, and
	// a receipt without a recorded key proves nothing.
	if cancellation.RequestKey == "" || (input.IdempotencyKey != "" && cancellation.RequestKey != input.IdempotencyKey) {
		writeJSON(w, 503, map[string]string{"error": "task cancellation readback is unavailable"})
		return
	}
	if cancellation.ID == "" || cancellation.TaskID != r.PathValue("id") || cancellation.Outcome != "CANCELLED" || (input.ExpectedAttemptID != "" && cancellation.AttemptID != input.ExpectedAttemptID) || (cancellation.State == "SETTLED" && !cancellation.TerminalRecorded) {
		writeJSON(w, 503, map[string]string{"error": "task cancellation readback is unavailable"})
		return
	}
	task, err := s.store.GetTask(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "task cancellation readback is unavailable"})
		return
	}
	status := http.StatusAccepted
	if cancellation.TerminalRecorded && cancellation.State == "SETTLED" {
		status = http.StatusOK
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, struct {
		Task         taskResponse        `json:"task"`
		Cancellation cancellationReceipt `json:"cancellation"`
	}{Task: toTaskResponse(task), Cancellation: cancellationReceipt{ExecutionMaintenance: cancellation, IdempotencyKey: cancellation.RequestKey}})
}

// cancellationReceipt is the public cancellation identity plus the request key
// the Controller recorded for it (a caller's key, or the compatibility key it
// assigned when the caller sent none), so a client can attribute the receipt.
type cancellationReceipt struct {
	store.ExecutionMaintenance
	IdempotencyKey string `json:"idempotency_key"`
}
