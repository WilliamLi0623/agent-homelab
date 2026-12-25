// The fixture read by these tests is a command approval request that a real App
// Server (codex-cli 0.177.4) sent on 2026-12-23 to a client that initialised with
// clientInfo only. This backend now also declares experimentalApi; the same server
// sends such a client the same fields for this request. Three values were replaced:
// threadId, turnId and cwd. Capture it again from a real server when the Codex
// version changes: availableDecisions is outside the stable schema, so a comparison
// of stable schemas does not show that the server stopped sending it.

package codexsession

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"
)

const (
	capturedApprovalFixture  = "testdata/command_approval_request_codex_0.177.4.json"
	capturedApprovalThreadID = "0199c1de-7a00-7000-8000-000000000001"
	capturedApprovalTurnID   = "0199c1de-7a00-7000-8000-000000000002"
	capturedApprovalCommand  = `"C:\\Windows\\System32\\WindowsPowerShell\\v1.0\\powershell.exe" -Command 'mkdir zz-approval-probe'`
	capturedApprovalCWD      = `C:\src\project`
)

func readCapturedApproval(t *testing.T) (raw []byte, request ServerRequest) {
	t.Helper()
	raw, err := os.ReadFile(capturedApprovalFixture)
	if err != nil {
		t.Fatal(err)
	}
	var message struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(raw, &message); err != nil {
		t.Fatalf("decode %s: %v", capturedApprovalFixture, err)
	}
	return raw, ServerRequest{ID: message.ID, Method: message.Method, Params: message.Params}
}

func assertCapturedApproval(t *testing.T, approval ApprovalRequest) {
	t.Helper()
	if string(approval.RequestID) != "0" || approval.ThreadID != capturedApprovalThreadID || approval.TurnID != capturedApprovalTurnID || approval.ItemID != "call_1" {
		t.Fatalf("captured approval ids=%+v", approval)
	}
	if approval.PublicID != "MA" || approval.Method != "item/commandExecution/requestApproval" || approval.Kind != "command" || approval.Reason != "Create the probe folder?" {
		t.Fatalf("captured approval public id=%q method=%q kind=%q reason=%q", approval.PublicID, approval.Method, approval.Kind, approval.Reason)
	}
	if approval.Command != capturedApprovalCommand || approval.CWD != capturedApprovalCWD {
		t.Fatalf("captured approval command=%q cwd=%q", approval.Command, approval.CWD)
	}
	if want := []string{"accept", "decline", "cancel"}; !reflect.DeepEqual(approval.Decisions, want) {
		t.Fatalf("captured approval decisions=%q want %q", approval.Decisions, want)
	}
}

func TestCapturedCommandApprovalIsParsed(t *testing.T) {
	_, request := readCapturedApproval(t)
	approval, err := ParseApprovalRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	assertCapturedApproval(t, approval)
}

func TestCapturedCommandApprovalResponseAllowsDeclineAndListedDecisions(t *testing.T) {
	_, request := readCapturedApproval(t)
	for _, decision := range []string{"accept", "decline", "cancel"} {
		t.Run(decision, func(t *testing.T) {
			result, err := BuildApprovalResponse(request.Method, request.Params, decision)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != `{"decision":"`+decision+`"}` {
				t.Fatalf("response=%s", encoded)
			}
		})
	}
	for _, decision := range []string{"acceptWithExecpolicyAmendment", "acceptForSession"} {
		t.Run(decision, func(t *testing.T) {
			if _, err := BuildApprovalResponse(request.Method, request.Params, decision); err == nil {
				t.Fatalf("decision %q should be rejected", decision)
			}
		})
	}
}

func TestCapturedCommandApprovalWithoutAvailableDecisionsIsUnsupported(t *testing.T) {
	_, request := readCapturedApproval(t)
	var params map[string]json.RawMessage
	if err := json.Unmarshal(request.Params, &params); err != nil {
		t.Fatal(err)
	}
	if _, ok := params["availableDecisions"]; !ok {
		t.Fatal("captured request does not carry availableDecisions")
	}
	delete(params, "availableDecisions")
	stripped, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	request.Params = stripped
	if _, err := ParseApprovalRequest(request); !errors.Is(err, ErrUnsupportedApproval) {
		t.Fatalf("error=%v want %v", err, ErrUnsupportedApproval)
	}
}

func TestCapturedCommandApprovalBecomesPendingInSessionManager(t *testing.T) {
	raw, request := readCapturedApproval(t)
	client, serverConn := newFakeAppServerClient(t)
	manager, err := NewSessionManager(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	thread := AppServerThread{ID: capturedApprovalThreadID, ModelProvider: "openai", Model: "gpt-6.3-astra", ReasoningEffort: stringPointer("medium"), ThreadSource: stringPointer(sessionUIServiceName)}
	session, err := manager.RegisterThread(thread, RoutePin{Mode: "normal", Provider: "openai", Model: "gpt-6.3-astra", Effort: "medium"})
	if err != nil {
		t.Fatal(err)
	}
	// The wire format is one message per line; the fixture is pretty-printed.
	var line bytes.Buffer
	if err := json.Compact(&line, raw); err != nil {
		t.Fatal(err)
	}
	line.WriteByte('\n')
	if _, err := serverConn.Write(line.Bytes()); err != nil {
		t.Fatal(err)
	}
	select {
	case notice := <-session.Notices:
		if notice.Approval == nil || !notice.Supported || notice.Error != "" {
			t.Fatalf("approval notice=%+v", notice)
		}
		assertCapturedApproval(t, *notice.Approval)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for approval")
	}
	manager.mu.RLock()
	pending, ok := manager.approvals[string(request.ID)]
	manager.mu.RUnlock()
	if !ok || pending.thread != capturedApprovalThreadID || pending.responding {
		t.Fatalf("pending approval=%+v found=%t", pending, ok)
	}
}
