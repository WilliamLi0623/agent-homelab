package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFix6TailClosedSchema(t *testing.T) {
	t.Parallel()
	logs := []string{
		`INFO "\u0070assword": \n{"a":"inert-first", "b":"inert-second"}; safe=visible`,
		"password:\u00a0{\nvalue: inert-second\n}",
		`{"safe":"visible-before"}`, `INFO`, `{"\u0070assword":[{"v":"inert-fifth-labelled-value"}],"safe":"visible-after"}`,
		`Authorization: Bearer inert-hidden-value`, `{"api\\x5fkey":{"a":"inert-hidden-value"}}`,
		`-----` + `BEGIN PRIVATE KEY-----`, `inert-hidden-value`, `token=inert-hidden-value`,
		`{"message":"{\"password\":\"inert-hidden-value\"}"}`,
		`inert-con\\nfigured-token`,
		"password: \v{\nvalue: inert-second",
		`"api\u005fkey": \u0020{invalid: ["inert-hidden-value"`,
	}
	event := `{"type":"status","run_id":"r-safe","attempt":1,"state":"running","byte_count":321,"line_count":12,"timestamp":"2026-10-14T00:00:00Z","outcome_uncertain":false,"truncated":false,"message":"inert-hidden-value"}`
	tests := []struct {
		name         string
		records      []string
		limit, count int
		truncated    bool
	}{
		{"raw", logs, 200, 0, false},
		{"raw-suffix", logs, 1, 0, false},
		{"unknown-fields", []string{event}, 200, 1, false},
		{"unknown-types", []string{strings.Replace(event, `"status"`, `"inert-hidden-value"`, 1)}, 200, 0, false},
		{"invalid-state", []string{strings.Replace(event, `"running"`, `"password=inert-hidden-value"`, 1)}, 200, 0, false},
		{"wrong-type", []string{strings.Replace(event, `"attempt":1`, `"attempt":"inert-hidden-value"`, 1)}, 200, 0, false},
		{"numeric-enum", []string{strings.Replace(event, `"type":"status"`, `"type":5`, 1)}, 200, 0, false},
		{"numeric-state", []string{strings.Replace(event, `"state":"running"`, `"state":5`, 1)}, 200, 0, false},
		{"bad-time", []string{strings.Replace(event, `2026-10-14T00:00:00Z`, `inert-hidden-value`, 1)}, 200, 0, false},
		{"impossible-time", []string{strings.Replace(event, `2026-10-14`, `2026-99-14`, 1)}, 200, 0, false},
		{"foreign-id", []string{strings.Replace(event, `r-safe`, `r-foreign`, 1)}, 200, 0, false},
		{"bad-exit", []string{strings.Replace(event, `"attempt":1`, `"exit_status":"inert-hidden-value","attempt":1`, 1)}, 200, 0, false},
		{"bad-flag", []string{strings.Replace(event, `"truncated":false`, `"truncated":"inert-hidden-value"`, 1)}, 200, 0, false},
		{"null-count", []string{strings.Replace(event, `"line_count":12`, `"line_count":null`, 1)}, 200, 0, false},
		{"negative-count", []string{strings.Replace(event, `"line_count":12`, `"line_count":-1`, 1)}, 200, 0, false},
		{"duplicate", []string{strings.Replace(event, `"attempt":1`, `"attempt":1,"attempt":2`, 1)}, 200, 0, false},
		{"trailing", []string{event + ` {"safe":"visible"}`}, 200, 0, false},
		{"worker-truncation", []string{strings.Replace(event, `"truncated":false`, `"truncated":true`, 1)}, 200, 1, true},
		{"suffix", append(append([]string{}, logs...), event, event, event), 2, 2, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var audit bytes.Buffer
			s := NewServer(newFakeProxmox(), credentialSSH{newFakeSSH(), tc.records}, testConfig(t), NewAuditLogger(&audit))
			args, _ := json.Marshal(map[string]any{"run_id": "r-safe", "lines": tc.limit})
			v, err := s.CallTool(context.Background(), "tail_run", args)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.Marshal(v)
			var out struct {
				Events     []map[string]any `json:"events"`
				Truncated  bool             `json:"truncated"`
				EventCount int              `json:"event_count"`
			}
			if err = json.Unmarshal(b, &out); err != nil {
				t.Fatal(err)
			}
			var fields map[string]any
			json.Unmarshal(b, &fields)
			allowed := map[string]bool{"run_id": true, "events": true, "event_count": true, "truncated": true}
			for k := range fields {
				if !allowed[k] {
					t.Errorf("unexpected reply field %s", k)
				}
			}
			if len(out.Events) != tc.count || out.EventCount != tc.count || out.Truncated != tc.truncated {
				t.Errorf("incorrect counts: %s", b)
			}
			eventFields := map[string]bool{"quiescent": true, "live_processes": true, "type": true, "run_id": true, "attempt": true, "state": true, "exit_status": true, "byte_count": true, "line_count": true, "timestamp": true, "outcome_uncertain": true, "truncated": true}
			for _, e := range out.Events {
				for k := range e {
					if !eventFields[k] {
						t.Errorf("unexpected event field %s", k)
					}
				}
				if e["byte_count"] != float64(321) || e["line_count"] != float64(12) {
					t.Errorf("lost counts: %v", e)
				}
			}
			for _, hidden := range []string{"inert-", "visible", "password", "Authorization", "PRIVATE KEY"} {
				if strings.Contains(string(b)+audit.String(), hidden) {
					t.Errorf("worker text returned: %s", hidden)
				}
			}
			if bytes.Count(audit.Bytes(), []byte("\n")) != 1 {
				t.Error("expected one audit")
			}
		})
	}
}
