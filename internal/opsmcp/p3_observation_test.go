package opsmcp

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestX4AmbiguousEventRemainsUnknown(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"running", "finished", "failed", "cancelled"} {
		e := P3EventObservation{State: state, OutcomeUncertain: true, Quiescent: true}
		if got := projectP3Event(e); got.State != RunStatusUnknown {
			t.Errorf("ambiguous %s projected as %s", state, got.State)
		}
	}
}

func TestP3RunOptionalResultCommitPresence(t *testing.T) {
	t.Parallel()
	r := StartRunRequest{Budget: testBudget(),
		WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "pve-node", Harness: HarnessCodex, Repo: "/work/example",
		BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md",
		CardID: "c1", IdempotencyKey: "c1:attempt:1:start",
	}
	for _, tc := range []struct {
		name string
		raw  string // Empty means the key is absent, rather than an empty JSON string.
		want string
		bad  bool
	}{
		{name: "absent"},
		{name: "sha1", raw: `"` + strings.Repeat("b", 40) + `"`, want: strings.Repeat("b", 40)},
		{name: "sha256", raw: `"` + strings.Repeat("c", 64) + `"`, want: strings.Repeat("c", 64)},
		{name: "empty", raw: `""`, bad: true},
		{name: "null", raw: `null`, bad: true},
		{name: "boolean", raw: `false`, bad: true},
		{name: "number", raw: `0`, bad: true},
		{name: "array", raw: `[]`, bad: true},
		{name: "object", raw: `{}`, bad: true},
		{name: "non_commit", raw: `"not-a-commit"`, bad: true},
		{name: "short_sha1", raw: `"` + strings.Repeat("a", 39) + `"`, bad: true},
		{name: "long_sha1", raw: `"` + strings.Repeat("a", 41) + `"`, bad: true},
		{name: "short_sha256", raw: `"` + strings.Repeat("a", 63) + `"`, bad: true},
		{name: "long_sha256", raw: `"` + strings.Repeat("a", 65) + `"`, bad: true},
		{name: "uppercase", raw: `"` + strings.Repeat("A", 40) + `"`, bad: true},
		{name: "non_hex", raw: `"` + strings.Repeat("g", 40) + `"`, bad: true},
		{name: "whitespace", raw: `" ` + strings.Repeat("a", 40) + `"`, bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := map[string]any{
				"protocol_version": 1, "request_hash": nativeRequest(r).Hash(), "attempt": 1, "run_id": runIdentity(r), "state": "running", "created": "2026-10-15T00:00:00Z",
				"harness": "codex", "base": r.BaseRef, "quiescent": false,
				"live_processes": 1, "cancel_requested": false,
				"bytes": 0, "lines": 0, "truncated": false, "outcome_uncertain": false,
			}
			if tc.raw != "" {
				status["result_commit"] = json.RawMessage(tc.raw)
			}
			b, err := json.Marshal(status)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeP3Run(b, r)
			if tc.bad {
				if !errors.Is(err, ErrOutcomeUncertain) || got != (P3RunObservation{}) {
					t.Fatalf("invalid optional result_commit accepted: observation=%+v, error=%v", got, err)
				}
				return
			}
			if err != nil || got.RunID != runIdentity(r) || got.State != "running" || got.ResultCommit != tc.want {
				t.Fatalf("valid optional result_commit: observation=%+v, error=%v", got, err)
			}
		})
	}
}
