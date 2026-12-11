package workerprotocol

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func detailBinding(t *testing.T) Binding {
	t.Helper()
	s := protocolSpec()
	d, err := s.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return Binding{TaskID: s.TaskID, AttemptID: s.AttemptID, SpecSHA256: d, KeyID: "key-1", JobUID: "job-uid", PodUID: "pod-uid"}
}

// Bytes exactly as an agentd built before error_detail existed writes them.
// New code must decode them canonically and accept them unchanged.
func TestOldReceiptBytesDecodeUnderNewCode(t *testing.T) {
	b := detailBinding(t)
	old, err := json.Marshal(struct {
		Version     int     `json:"version"`
		Binding     Binding `json:"binding"`
		OperationID string  `json:"operation_id"`
		Revision    int64   `json:"revision"`
		State       string  `json:"state"`
		ErrorCode   string  `json:"error_code,omitempty"`
	}{Version, b, "turn-1", 1, Failed, "setup_failed"})
	if err != nil {
		t.Fatal(err)
	}
	var r TurnReceipt
	if err := DecodeCanonical(old, &r); err != nil {
		t.Fatal("old receipt bytes refused by new decoder", err)
	}
	if err := r.ValidateFor(b, 1, "turn-1"); err != nil {
		t.Fatal("old receipt without detail refused", err)
	}
	if r.ErrorDetail != "" {
		t.Fatal("absent detail invented")
	}
	again, _ := json.Marshal(r)
	if string(again) != string(old) {
		t.Fatal("old receipt bytes are not reproduced canonically")
	}
}

func TestReceiptSetupDetailVocabulary(t *testing.T) {
	b := detailBinding(t)
	base := TurnReceipt{Version: Version, Binding: b, OperationID: "turn-1", Revision: 1, State: Failed, ErrorCode: "setup_failed"}
	for _, detail := range []string{
		"tools/tool_unsupported:git",
		"source.budget/tool_unsupported:git",
		"source.checkout/git_exit:128",
		"source.fetch/git_exit:1",
		"source.fetch/git_exit:255",
		"source.policy/denied",
		"source.resolve/not_found",
		"home/invalid",
		"route/invalid",
		"workspace/invalid",
		"source.budget/timeout",
		"source.verify/resource_limit",
		"internal/internal",
	} {
		r := base
		r.ErrorDetail = detail
		if err := r.ValidateFor(b, 1, "turn-1"); err != nil {
			t.Errorf("%s refused: %v", detail, err)
		}
		raw, _ := json.Marshal(r)
		var back TurnReceipt
		if DecodeCanonical(raw, &back) != nil || back != r {
			t.Errorf("%s does not round-trip canonically", detail)
		}
	}
	for _, detail := range []string{
		"tool_unsupported:git", // stage is mandatory
		"source.checkout/git_exit",
		"source.checkout/git_exit:0",
		"source.checkout/git_exit:256",
		"source.checkout/git_exit:01",
		"source.checkout/git_exit:-1",
		"source.checkout/fatal: unknown option",
		"source.checkout/unknown_class",
		"unknown.stage/internal",
		"source.checkout/internal/extra",
		"/etc/passwd",
		"https://example.invalid/x",
		"source.checkout/internal\n",
		" source.checkout/internal",
		"source.checkout/" + strings.Repeat("a", 300),
		strings.Repeat("x", 4096),
	} {
		r := base
		r.ErrorDetail = detail
		if !errors.Is(r.ValidateFor(b, 1, "turn-1"), ErrProtocol) {
			t.Errorf("%q accepted", detail)
		}
	}
	// Detail is only meaningful on a failed setup; any other use is invalid.
	for _, edit := range []func(*TurnReceipt){
		func(r *TurnReceipt) { r.ErrorCode = "execution_failed" },
		func(r *TurnReceipt) { r.State = Unknown; r.ErrorCode = "outcome_unknown" },
		func(r *TurnReceipt) { r.State = Cancelled; r.ErrorCode = "cancelled" },
		func(r *TurnReceipt) { r.State = Running; r.ErrorCode = "" },
		func(r *TurnReceipt) {
			zero := 0
			r.State, r.ErrorCode, r.ThreadID, r.CommitSHA, r.ValidationExitCode = Succeeded, "", "thread", strings.Repeat("d", 40), &zero
		},
	} {
		r := base
		r.ErrorDetail = "source.checkout/git_exit:128"
		edit(&r)
		if !errors.Is(r.ValidateFor(b, 1, "turn-1"), ErrProtocol) {
			t.Errorf("detail accepted on %s/%s", r.State, r.ErrorCode)
		}
	}
}

func TestUnknownReceiptFieldStillRefused(t *testing.T) {
	b := detailBinding(t)
	r := TurnReceipt{Version: Version, Binding: b, OperationID: "turn-1", Revision: 1, State: Failed, ErrorCode: "setup_failed", ErrorDetail: "tools/tool_unsupported:git"}
	raw, _ := json.Marshal(r)
	extended := strings.TrimSuffix(string(raw), "}") + `,"error_text":"x"}`
	var back TurnReceipt
	if !errors.Is(DecodeCanonical([]byte(extended), &back), ErrProtocol) {
		t.Fatal("unknown receipt field accepted")
	}
}

func TestSetupDetailBuilder(t *testing.T) {
	if got := SetupDetail("source.checkout", "git_exit", 128); got != "source.checkout/git_exit:128" {
		t.Fatal(got)
	}
	if got := SetupDetail("tools", "tool_unsupported:git", 0); got != "tools/tool_unsupported:git" {
		t.Fatal(got)
	}
	// Anything outside the vocabulary collapses to the fixed internal detail.
	for _, bad := range [][2]string{{"source.checkout", "git_exit"}, {"nope", "internal"}, {"tools", "nope"}, {"tools", "fatal: /x"}} {
		if got := SetupDetail(bad[0], bad[1], 0); got != "internal/internal" {
			t.Errorf("%v -> %s", bad, got)
		}
	}
	if got := SetupDetail("source.checkout", "git_exit", 999); got != "internal/internal" {
		t.Fatal(got)
	}
}

func TestReceiptForPeerStripsDetailForOldControllers(t *testing.T) {
	b := detailBinding(t)
	r := TurnReceipt{Version: Version, Binding: b, OperationID: "turn-1", Revision: 1, State: Failed, ErrorCode: "setup_failed", ErrorDetail: "tools/tool_unsupported:git"}
	if got := r.ForPeer(false); got.ErrorDetail != "" || got.ErrorCode != "setup_failed" || got.State != Failed {
		t.Fatal("old peer receives detail", got)
	}
	if got := r.ForPeer(true); got != r {
		t.Fatal("new peer lost detail")
	}
	// The stripped receipt is exactly what an old Controller's strict decoder accepts.
	raw, _ := json.Marshal(r.ForPeer(false))
	if strings.Contains(string(raw), "error_detail") {
		t.Fatal("stripped receipt still names the field")
	}
}
