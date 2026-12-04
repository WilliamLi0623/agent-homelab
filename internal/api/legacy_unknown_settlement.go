package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// Legacy UNKNOWN settlement (see store.SettleLegacyUnknown and
// docs/runbooks/legacy-unknown-settlement.md): record-only, behind the
// task-recovery operator gate, no platform call. The operator lists the rows,
// dry-runs one exact row, submits it once with a single-use nonce and reads
// the result back by that nonce.

type legacySettlementRequest struct {
	Kind         string                  `json:"kind"`
	Expected     *store.LegacyUnknownRow `json:"expected"`
	Outcome      string                  `json:"outcome"`
	Nonce        string                  `json:"nonce"`
	Confirmation string                  `json:"confirmation"`
	EvidenceRef  string                  `json:"evidence_ref"`
	// DryRun must be stated explicitly: an omitted value is refused, so a
	// submission is never made by default.
	DryRun *bool `json:"dry_run"`
}

func (s *Server) listLegacyUnknown(writer http.ResponseWriter, request *http.Request) {
	rows, err := s.store.ListLegacyUnknownRows(request.Context())
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "list legacy rows failed"})
		return
	}
	if rows == nil {
		rows = []store.LegacyUnknownRow{}
	}
	writeJSON(writer, http.StatusOK, map[string]any{"rows": rows})
}

func (s *Server) settleLegacyUnknown(writer http.ResponseWriter, request *http.Request) {
	var input legacySettlementRequest
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decodeSingleJSONObject(decoder, &input); err != nil || input.Expected == nil || input.DryRun == nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "kind, expected, outcome, nonce, confirmation, evidence_ref and dry_run are required"})
		return
	}
	settlement := store.LegacySettlement{
		Kind: input.Kind, Expected: *input.Expected, Outcome: input.Outcome, Nonce: input.Nonce,
		Audit: store.ReconcileAudit{Operator: store.LegacySettlementOperator, Confirmation: strings.TrimSpace(input.Confirmation), EvidenceRef: strings.TrimSpace(input.EvidenceRef)},
	}
	if *input.DryRun {
		plan, err := s.store.PlanLegacySettlement(request.Context(), settlement)
		if err != nil {
			writeLegacyRefusal(writer, err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"dry_run": true, "plan": plan})
		return
	}
	receipt, err := s.store.SettleLegacyUnknown(request.Context(), settlement)
	if err != nil {
		writeLegacyRefusal(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"dry_run": false, "receipt": receipt})
}

func (s *Server) readLegacySettlement(writer http.ResponseWriter, request *http.Request) {
	receipt, found, err := s.store.GetLegacySettlement(request.Context(), request.PathValue("nonce"))
	switch {
	case errors.Is(err, store.ErrLegacySettlementInvalid):
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "invalid nonce"})
	case err != nil:
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "read legacy settlement failed"})
	case !found:
		writeJSON(writer, http.StatusNotFound, map[string]string{"error": "nonce not consumed"})
	default:
		writeJSON(writer, http.StatusOK, map[string]any{"receipt": receipt})
	}
}

func writeLegacyRefusal(writer http.ResponseWriter, err error) {
	for _, refusal := range []struct {
		err    error
		code   int
		reason string
	}{
		{store.ErrLegacySettlementInvalid, http.StatusBadRequest, ""},
		{store.ErrLegacySettlementNotFound, http.StatusNotFound, "not_found"},
		{store.ErrLegacySettlementKind, http.StatusConflict, "kind_mismatch"},
		{store.ErrLegacySettlementIdentity, http.StatusConflict, "wrong_identity"},
		{store.ErrLegacySettlementNotUnknown, http.StatusConflict, "not_legacy_unknown"},
		{store.ErrLegacySettlementChanged, http.StatusConflict, "row_changed"},
		{store.ErrLegacySettlementNonceUsed, http.StatusConflict, "nonce_used"},
		{store.ErrLegacySettlementBlocked, http.StatusConflict, "blocked"},
		{store.ErrLegacyCloseNotPlanned, http.StatusConflict, "not_planned"},
		{store.ErrLegacyCloseNotFenced, http.StatusConflict, "not_fenced"},
		{store.ErrLegacyCloseFenceMismatch, http.StatusConflict, "fence_mismatch"},
	} {
		if errors.Is(err, refusal.err) {
			body := map[string]string{"error": refusal.err.Error()}
			if refusal.reason != "" {
				body["refusal"] = refusal.reason
			}
			writeJSON(writer, refusal.code, body)
			return
		}
	}
	// Anything else (a failed write or commit) left no committed change
	// that the caller can rely on; the outcome is read back by nonce.
	writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "legacy settlement failed; read back by nonce before any new submission"})
}

// Legacy task closure (see store.CloseLegacyTask): after S01-S18, a PLANNED
// legacy task whose every attempt is fenced by a completed settlement is
// recorded CANCELLED with the outcome closed_by_legacy_settlement. Same gate,
// same dry-run/submit/read-back discipline; read back by nonce through the
// settlements/{nonce} route.

type legacyClosureRequest struct {
	Expected     *store.LegacyTaskRow `json:"expected"`
	Nonce        string               `json:"nonce"`
	Confirmation string               `json:"confirmation"`
	EvidenceRef  string               `json:"evidence_ref"`
	DryRun       *bool                `json:"dry_run"`
}

func (s *Server) listLegacyTasks(writer http.ResponseWriter, request *http.Request) {
	tasks, err := s.store.ListLegacyClosableTasks(request.Context())
	if err != nil {
		writeJSON(writer, http.StatusInternalServerError, map[string]string{"error": "list legacy tasks failed"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"tasks": tasks})
}

func (s *Server) closeLegacyTask(writer http.ResponseWriter, request *http.Request) {
	var input legacyClosureRequest
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decodeSingleJSONObject(decoder, &input); err != nil || input.Expected == nil || input.DryRun == nil {
		writeJSON(writer, http.StatusBadRequest, map[string]string{"error": "expected, nonce, confirmation, evidence_ref and dry_run are required"})
		return
	}
	closure := store.LegacyTaskClosure{
		Expected: *input.Expected, Nonce: input.Nonce,
		Audit: store.ReconcileAudit{Operator: store.LegacySettlementOperator, Confirmation: strings.TrimSpace(input.Confirmation), EvidenceRef: strings.TrimSpace(input.EvidenceRef)},
	}
	if *input.DryRun {
		plan, err := s.store.PlanLegacyTaskClosure(request.Context(), closure)
		if err != nil {
			writeLegacyRefusal(writer, err)
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"dry_run": true, "plan": plan})
		return
	}
	receipt, err := s.store.CloseLegacyTask(request.Context(), closure)
	if err != nil {
		writeLegacyRefusal(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"dry_run": false, "receipt": receipt})
}
