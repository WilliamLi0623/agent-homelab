package opsmcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// completionReceipt is the immutable, bounded result of an observed operation.
// It is not current inventory/run status or evidence of result custody. The
// digest binds it to the exact journal request; it is not a signature.
type completionReceipt struct {
	RequestDigest string
	Result        json.RawMessage
}

func completionRequestDigest(o *operation) string {
	data, _ := json.Marshal(struct {
		Kind, Card, Key string
		Params          json.RawMessage
	}{o.Kind, o.Card, o.Key, o.Params})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Decode only the closed result shape for this kind, including required fields.
// Returning fresh values also prevents a caller from modifying saved evidence.
func decodeCompletion(data json.RawMessage, v any) bool {
	if json.Unmarshal(data, v) != nil {
		return false
	}
	canonical, err := json.Marshal(v)
	return err == nil && bytes.Equal(data, canonical)
}

func completionReply(o *operation, operations map[string]*operation) (any, error) {
	c := o.Completed
	if c == nil || c.RequestDigest != completionRequestDigest(o) {
		return nil, ErrOutcomeUncertain
	}
	switch o.Kind {
	case "create_worker":
		var req CreateWorkerRequest
		var v WorkerView
		if json.Unmarshal(o.Params, &req) != nil || req.CardID != o.Card || req.IdempotencyKey != o.Key || req.Profile != o.Profile ||
			!decodeCompletion(c.Result, &v) || o.Worker == nil || v != *o.Worker ||
			v.VMID != o.VMID || validateVMID(v.VMID) != nil || v.CardID != o.Card || v.Profile != o.Profile ||
			(v.Profile != ProfileStandard && v.Profile != ProfileLarge) {
			return nil, ErrOutcomeUncertain
		}
		if v.Status != WorkerStatusRunning {
			return nil, ErrOutcomeUncertain
		}
		return v, nil
	case "start_run":
		var v RunRecord
		if o.Start == nil || o.RunID == "" || !decodeCompletion(c.Result, &v) || validateRun(v, o.RunID, o.Start) != nil {
			return nil, ErrOutcomeUncertain
		}
		return v, nil
	case "cancel_run", "collect_run":
		var req map[string]string
		start := operations[stepKey(o.Card, o.Attempt, "start")]
		if json.Unmarshal(o.Params, &req) != nil || len(req) != 1 || req["run_id"] != o.RunID ||
			start == nil || start.Start == nil || start.Card != o.Card || start.Attempt != o.Attempt || o.RunID != runIdentity(*start.Start) {
			return nil, ErrOutcomeUncertain
		}
		if o.Kind == "collect_run" {
			var v CollectResult
			if !persistedSettlement(start) || !decodeCompletion(c.Result, &v) || v.RunID != o.RunID || !terminal(v.Status) ||
				(start.Terminal != nil && start.Terminal.Status != v.Status) {
				return nil, ErrOutcomeUncertain
			}
			return v, nil
		}
		v := map[string]any{"run_id": o.RunID, "canceled": true}
		expected, _ := json.Marshal(v)
		if o.Receipt != nativeRequest(*start.Start).CancellationReceipt() ||
			!bytes.Equal(c.Result, expected) || (start.Terminal != nil && start.Terminal.Status != RunStatusCanceled) {
			return nil, ErrOutcomeUncertain
		}
		return v, nil
	case "destroy_worker":
		var req DestroyWorkerParams
		if o.Receipt == "" || !persistedSettlement(operations[stepKey(o.Card, o.Attempt, "start")]) || json.Unmarshal(o.Params, &req) != nil || req.CardID != o.Card || req.IdempotencyKey != o.Key || req.VMID != o.VMID || validateVMID(o.VMID) != nil {
			return nil, ErrOutcomeUncertain
		}
		v := map[string]any{"vmid": o.VMID, "destroyed": true}
		expected, _ := json.Marshal(v)
		if !bytes.Equal(c.Result, expected) {
			return nil, ErrOutcomeUncertain
		}
		return v, nil
	case "snapshot_vm101", "rollback_vm101":
		v := map[string]any{"settled": true, "vmid": 101}
		expected, _ := json.Marshal(v)
		if o.VMID != 101 || o.Receipt == "" || !bytes.Equal(c.Result, expected) {
			return nil, ErrOutcomeUncertain
		}
		return v, nil
	}
	return nil, ErrOutcomeUncertain
}
