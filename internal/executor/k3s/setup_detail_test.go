package k3s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"testing"

	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// rawStartReply answers the worker start with exact bytes built by encode.
func rawStartReply(f *reviewControl, seen *http.Header, encode func(wp.TurnRequest) string) {
	f.inject = func(r *http.Request) (*http.Response, bool) {
		if !strings.HasSuffix(r.URL.Path, "/proxy/v1/start") {
			return nil, false
		}
		*seen = r.Header.Clone()
		var req wp.TurnRequest
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			return nil, false
		}
		return ambiguousReply(200, encode(req)), true
	}
}

func failedReceipt(req wp.TurnRequest, detail string) wp.TurnReceipt {
	return wp.TurnReceipt{Version: wp.Version, Binding: req.Binding, OperationID: req.OperationID, Revision: req.Revision, State: wp.Failed, ErrorCode: "setup_failed", ErrorDetail: detail}
}

// Cross-version matrix, new Controller side: an old agentd (no field), a new
// agentd (enumerated field), and invalid values that must stay UNKNOWN.
func TestControllerRecordsSetupDetailAcrossWorkerVersions(t *testing.T) {
	for _, tc := range []struct {
		name, detail string
		raw          func(wp.TurnRequest) string
		wantUnknown  bool
	}{
		{name: "old_agentd_without_field", raw: func(req wp.TurnRequest) string {
			// Bytes as a pre-change agentd encodes them: the struct had no field.
			b, _ := json.Marshal(struct {
				Version     int        `json:"version"`
				Binding     wp.Binding `json:"binding"`
				OperationID string     `json:"operation_id"`
				Revision    int64      `json:"revision"`
				State       string     `json:"state"`
				ErrorCode   string     `json:"error_code,omitempty"`
			}{wp.Version, req.Binding, req.OperationID, req.Revision, wp.Failed, "setup_failed"})
			return string(b)
		}},
		{name: "new_agentd_with_detail", detail: "source.budget/tool_unsupported:git"},
		{name: "unknown_detail_value", detail: "source.budget/no_such_class", wantUnknown: true},
		{name: "free_text_detail", detail: "fatal: unknown option --attr-source", wantUnknown: true},
		{name: "oversized_detail", detail: "source.checkout/" + strings.Repeat("x", 9000), wantUnknown: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewControl(t)
			ctx := context.Background()
			h := f.handle(t)
			if _, err := f.db.PinExecutionTarget(ctx, f.task, f.attempt, h.ExternalID, "job-uid", "pod-original", "pod-uid"); err != nil {
				t.Fatal(err)
			}
			var seen http.Header
			encode := tc.raw
			if encode == nil {
				encode = func(req wp.TurnRequest) string {
					b, _ := json.Marshal(failedReceipt(req, tc.detail))
					return string(b)
				}
			}
			rawStartReply(f, &seen, encode)
			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(previous)
			job, err := f.executor.Observe(ctx, f.attempt)
			log.SetOutput(previous)
			if seen.Get(wp.HeaderReceiptDetail) != wp.ReceiptDetailVersion {
				t.Fatal("Controller did not declare that it decodes receipt detail")
			}
			turn, readErr := f.db.GetExecutionTurn(ctx, f.task, f.attempt, 1)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantUnknown {
				if !errors.Is(err, ErrUnknown) || turn.Receipt != nil || turn.State == wp.Failed {
					t.Fatalf("invalid detail settled: err=%v state=%s", err, turn.State)
				}
				if strings.Contains(logs.String(), "worker setup failed") {
					t.Fatal("invalid receipt logged as a setup failure")
				}
				return
			}
			if err != nil || job.State != JobFailed {
				t.Fatalf("observe = %+v, %v", job, err)
			}
			if turn.Receipt == nil || turn.Receipt.ErrorCode != "setup_failed" || turn.Receipt.ErrorDetail != tc.detail {
				t.Fatalf("stored receipt = %+v", turn.Receipt)
			}
			want := "worker setup failed task=" + f.task + " attempt=" + f.attempt + " revision=1 code=setup_failed detail="
			if tc.detail == "" {
				want += "none"
			} else {
				want += tc.detail
			}
			if strings.Count(logs.String(), "worker setup failed") != 1 || !strings.Contains(logs.String(), want+"\n") {
				t.Fatalf("log = %q, want %q", logs.String(), want)
			}
		})
	}
}
