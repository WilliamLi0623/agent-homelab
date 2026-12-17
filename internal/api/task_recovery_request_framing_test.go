package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// A privileged recovery request is exactly one JSON object. Anything but
// whitespace after it must be refused before any Store or reconciler call.

const (
	attemptFramingFailure = `{"error":"invalid reconciliation request"}`
	releaseFramingFailure = `{"error":"vmid, generation, kube_node, and proof are required and valid"}`
)

var trailingData = map[string]string{
	"garbage":          ` {BROKEN-CONFIRMATION`,
	"garbage_no_space": `BROKEN`,
	"second_object":    ` {}`,
	"second_identical": "\n__BODY__",
	"truncated":        ` {"confirmation":`,
	"null_value":       ` null`,
	"array":            ` []`,
	"closing_brace":    `}`,
	"comma":            `,`,
	"over_limit":       "\n" + strings.Repeat(" ", 1<<20) + "x",
}

func framingRoute(t *testing.T, route string) (*Server, string, string, any, func() string) {
	t.Helper()
	server, database, dbPath := newTaskRecoveryServer(t, testTaskRecoveryToken)
	taskID, attemptID := createTaskAndAttempt(t, server)
	if route == "release" {
		// Capacity is claimed before the attempt becomes UNKNOWN: the store
		// refuses a new claim for an UNKNOWN attempt.
		createReleaseFixtureAtStep(t, database, taskID, attemptID, store.ReleaseStepCordon)
	}
	markAttemptUnknown(t, dbPath, taskID, attemptID)
	url := "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/reconcile"
	var body any = echoedReconcileBody(taskID, attemptID, "EXECUTION_FAILED")
	if route == "release" {
		url = "/v1/tasks/" + taskID + "/attempts/" + attemptID + "/release/reconcile"
		body = releaseBodyFor(t, database, taskID, attemptID, "framing-nonce", func(b map[string]any) { b["resolution"] = store.ReleaseResolutionObserved })
	}
	raw := openRawFixture(t, dbPath)
	return server, url, taskID + "/" + attemptID, body, func() string { return durableSnapshot(t, raw) }
}

func TestRecoveryRequestsRejectTrailingData(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"attempt", "release"} {
		for name, trailing := range trailingData {
			t.Run(route+"/"+name, func(t *testing.T) {
				server, url, _, body, snapshot := framingRoute(t, route)
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				payload := string(encoded) + strings.ReplaceAll(trailing, "__BODY__", string(encoded))
				before := snapshot()
				recorder := httptest.NewRecorder()
				server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, payload))
				want := attemptFramingFailure
				if route == "release" {
					want = releaseFramingFailure
				}
				if recorder.Code != http.StatusBadRequest || strings.TrimSpace(recorder.Body.String()) != want {
					t.Fatalf("status = %d, body = %s; want sanitized 400 %s", recorder.Code, recorder.Body.String(), want)
				}
				if strings.Contains(recorder.Body.String(), "BROKEN") {
					t.Fatalf("response echoes request data: %s", recorder.Body.String())
				}
				if snapshot() != before {
					t.Fatal("rejected request mutated state, nonce ledger or audit")
				}
			})
		}
	}
}

func TestRecoveryRequestsAllowTrailingWhitespace(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"attempt", "release"} {
		t.Run(route, func(t *testing.T) {
			server, url, _, body, snapshot := framingRoute(t, route)
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			before := snapshot()
			recorder := httptest.NewRecorder()
			server.ServeHTTP(recorder, recoveryRequest(t, http.MethodPost, url, testTaskRecoveryToken, string(encoded)+" \n\t\r\n  "))
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
			}
			if snapshot() == before {
				t.Fatal("legitimate request did not settle")
			}
		})
	}
}
