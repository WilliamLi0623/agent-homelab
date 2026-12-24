package codexsession

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestBuildApprovalResponseAcceptsOnlyAdvertisedEphemeralCommandDecisions(t *testing.T) {
	params := json.RawMessage(`{"availableDecisions":["accept","decline","cancel"]}`)
	result, err := BuildApprovalResponse("item/commandExecution/requestApproval", params, "accept")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"decision":"accept"}` {
		t.Fatalf("response=%s", encoded)
	}
}

func TestBuildApprovalResponseRejectsUnadvertisedAndSessionWideDecisions(t *testing.T) {
	params := json.RawMessage(`{"availableDecisions":["accept","decline"]}`)
	for _, decision := range []string{"cancel", "acceptForSession"} {
		t.Run(decision, func(t *testing.T) {
			if _, err := BuildApprovalResponse("item/commandExecution/requestApproval", params, decision); err == nil {
				t.Fatalf("decision %q should be rejected", decision)
			}
		})
	}
}

// The App Server also accepts decisions for a file change that outlast it.
func TestFileChangeResponseAllowsOnlyDecisionsForThisRequest(t *testing.T) {
	params := json.RawMessage(`{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1"}`)
	for decision, allowed := range map[string]bool{
		"accept": true, "decline": true, "cancel": true,
		"acceptForSession": false, "unknown": false, "": false,
	} {
		t.Run(decision, func(t *testing.T) {
			result, err := BuildApprovalResponse("item/fileChange/requestApproval", params, decision)
			if !allowed {
				if err == nil {
					t.Fatalf("decision %q was answered with %v", decision, result)
				}
				return
			}
			if want := map[string]string{"decision": decision}; err != nil || !reflect.DeepEqual(result, want) {
				t.Fatalf("result=%v error=%v", result, err)
			}
		})
	}
}

func TestFileChangeForASessionWideWriteGrantIsUnsupported(t *testing.T) {
	for name, test := range map[string]struct {
		grant     string
		supported bool
	}{
		"absent":        {"", true},
		"null":          {`,"grantRoot":null`, true},
		"a directory":   {`,"grantRoot":"/src/project"`, false},
		"empty":         {`,"grantRoot":""`, false},
		"unknown shape": {`,"grantRoot":{"path":"/"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			const method = "item/fileChange/requestApproval"
			params := json.RawMessage(`{"threadId":"t","turnId":"u","itemId":"i"` + test.grant + `}`)
			approval, err := ParseApprovalRequest(ServerRequest{ID: json.RawMessage("1"), Method: method, Params: params})
			if test.supported != (err == nil) || (err != nil && !errors.Is(err, ErrUnsupportedApproval)) {
				t.Fatalf("approval=%+v error=%v, want supported=%t", approval, err, test.supported)
			}
			for _, decision := range []string{"accept", "decline", "cancel"} {
				if _, err := BuildApprovalResponse(method, params, decision); test.supported != (err == nil) {
					t.Fatalf("answer %q error=%v, want allowed=%t", decision, err, test.supported)
				}
			}
		})
	}
}

func TestBuildApprovalResponseFailsClosedForPermissionGrantRequests(t *testing.T) {
	if _, err := BuildApprovalResponse("item/permissions/requestApproval", json.RawMessage(`{"additionalPermissions":{"network":{"enabled":true}}}`), "accept"); err == nil {
		t.Fatal("permission grants need a separately designed explicit scope and profile UI")
	}
}

func TestBuildApprovalResponseRejectsUnknownApprovalMethods(t *testing.T) {
	if _, err := BuildApprovalResponse("item/future/requestApproval", json.RawMessage(`{}`), "accept"); err == nil {
		t.Fatal("unknown approval method must fail closed")
	}
}

// The two functions must agree on every request: what the card offers is exactly
// what can be sent.
func TestCommandApprovalDecisionsAreTheSameWhenParsedAndAnswered(t *testing.T) {
	const amendment = `{"acceptWithExecpolicyAmendment":{"execpolicy_amendment":["mkdir"]}}`
	for _, test := range []struct {
		name   string
		fields string
		want   []string
	}{
		{"decline is added", `"availableDecisions":["accept",` + amendment + `,"cancel"]`, []string{"accept", "decline", "cancel"}},
		{"decline is not repeated", `"availableDecisions":["cancel","decline","accept"]`, []string{"accept", "decline", "cancel"}},
		{"accept is not added", `"availableDecisions":["cancel"]`, []string{"decline", "cancel"}},
		{"cancel is not added", `"availableDecisions":["accept"]`, []string{"accept", "decline"}},
		{"only decline", `"availableDecisions":["decline"]`, []string{"decline"}},
		{"only persisting decisions", `"availableDecisions":["acceptForSession",` + amendment + `]`, nil},
		{"empty list", `"availableDecisions":[]`, nil},
		{"null list", `"availableDecisions":null`, nil},
		{"no list", `"kind":"command"`, nil},
		{"null permissions", `"availableDecisions":["accept"],"additionalPermissions":null`, []string{"accept", "decline"}},
		{"network permission", `"availableDecisions":["accept","cancel"],"additionalPermissions":{"network":{"enabled":true},"fileSystem":null}`, nil},
		{"empty permissions", `"availableDecisions":["accept","cancel"],"additionalPermissions":{}`, nil},
		{"no network context", `"availableDecisions":["accept"],"networkApprovalContext":null`, []string{"accept", "decline"}},
		{"network context", `"availableDecisions":["accept","cancel"],"networkApprovalContext":{"host":"example.invalid","protocol":"https"}`, nil},
		{"network context of an unknown shape", `"availableDecisions":["accept","cancel"],"networkApprovalContext":""`, nil},
		{"permissions of an unknown shape", `"availableDecisions":["accept","cancel"],"additionalPermissions":false`, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			const method = "item/commandExecution/requestApproval"
			params := json.RawMessage(`{"threadId":"thread-1","turnId":"turn-1","itemId":"item-1","command":"mkdir probe",` + test.fields + `}`)
			approval, err := ParseApprovalRequest(ServerRequest{ID: json.RawMessage("1"), Method: method, Params: params})
			if test.want == nil && !errors.Is(err, ErrUnsupportedApproval) || test.want != nil && err != nil {
				t.Errorf("parse error=%v", err)
			}
			if !reflect.DeepEqual(approval.Decisions, test.want) {
				t.Errorf("offered decisions=%q want %q", approval.Decisions, test.want)
			}
			var answerable []string
			for _, decision := range []string{"accept", "decline", "cancel", "acceptForSession", "acceptWithExecpolicyAmendment"} {
				if _, err := BuildApprovalResponse(method, params, decision); err == nil {
					answerable = append(answerable, decision)
				}
			}
			if !reflect.DeepEqual(answerable, test.want) {
				t.Errorf("answerable decisions=%q want %q", answerable, test.want)
			}
		})
	}
}
