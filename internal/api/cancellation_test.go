package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

type apiCancellationStore struct{ db *store.Store }

func (c apiCancellationStore) RequestCancellation(ctx context.Context, task string, in store.CancellationRequest) (store.ExecutionMaintenance, error) {
	return c.db.RequestTaskCancellation(ctx, task, in)
}

type apiCancellationSpy struct {
	calls  int
	last   store.CancellationRequest
	result store.ExecutionMaintenance
	err    error
}

func (c *apiCancellationSpy) RequestCancellation(_ context.Context, _ string, in store.CancellationRequest) (store.ExecutionMaintenance, error) {
	c.calls++
	c.last = in
	return c.result, c.err
}
func cancellationCall(t *testing.T, s *Server, id, suffix, body string) (int, map[string]json.RawMessage) {
	t.Helper()
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/v1/tasks/"+id+"/"+suffix, strings.NewReader(body)))
	var result map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatalf("invalid response %d %s", w.Code, w.Body.String())
	}
	return w.Code, result
}
func cancellationIdentity(t *testing.T, body map[string]json.RawMessage) store.ExecutionMaintenance {
	t.Helper()
	var out store.ExecutionMaintenance
	if json.Unmarshal(body["cancellation"], &out) != nil || out.ID == "" {
		t.Fatal("missing cancellation identity")
	}
	return out
}

func TestCancellationAPIColdReplayRemainsBoundAcrossRetry(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	id := createTestTask(t, s)
	if err := s.EnableTaskCancellation(apiCancellationStore{s.store}); err != nil {
		t.Fatal(err)
	}
	code, body := cancellationCall(t, s, id, "cancellations", `{"idempotency_key":"cold-key"}`)
	if code != 200 {
		t.Fatalf("cold status=%d", code)
	}
	first := cancellationIdentity(t, body)
	if first.State != "SETTLED" || first.AttemptID != "" {
		t.Fatal("cold identity wrong", first)
	}
	_, next, err := s.store.RetryTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	code, body = cancellationCall(t, s, id, "cancellations", `{"idempotency_key":"cold-key"}`)
	if code != 200 || cancellationIdentity(t, body).ID != first.ID {
		t.Fatal("old key was rebound")
	}
	var task taskResponse
	if json.Unmarshal(body["task"], &task) != nil || task.State != "PLANNED" {
		t.Fatal("old cancellation changed current task")
	}
	code, _ = cancellationCall(t, s, id, "cancel", ``)
	if code != 409 {
		t.Fatalf("ambiguous compatibility cancel after cold retry=%d", code)
	}
	code, _ = cancellationCall(t, s, id, "cancellations", `{"expected_attempt_id":"`+next.ID+`","idempotency_key":"cold-key"}`)
	if code != 409 {
		t.Fatalf("old key accepted new target=%d", code)
	}
	code, body = cancellationCall(t, s, id, "cancellations", `{"expected_attempt_id":"`+next.ID+`","idempotency_key":"next-key"}`)
	if code != 200 || cancellationIdentity(t, body).AttemptID != next.ID {
		t.Fatalf("explicit cancellation=%d", code)
	}
}
func TestCancellationAPICompletionAndPendingAreDifferent(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	id := createTestTask(t, s)
	spy := &apiCancellationSpy{result: store.ExecutionMaintenance{ID: "cancel-one", TaskID: id, AttemptID: "attempt-one", RequestKey: "stable-key", Outcome: "CANCELLED", State: "REQUESTED", CleanupState: "PENDING"}}
	if err := s.EnableTaskCancellation(spy); err != nil {
		t.Fatal(err)
	}
	input := `{"expected_attempt_id":"attempt-one","idempotency_key":"stable-key"}`
	for _, path := range []string{"cancel", "cancellations"} {
		code, body := cancellationCall(t, s, id, path, input)
		if code != 202 || cancellationIdentity(t, body).State != "REQUESTED" {
			t.Fatalf("request acceptance reported complete %d", code)
		}
	}
	if spy.calls != 2 || spy.last.ExpectedAttemptID != "attempt-one" || spy.last.IdempotencyKey != "stable-key" {
		t.Fatal("handler lost identity")
	}
	spy.result.State = "SETTLED"
	spy.result.TerminalRecorded = true
	code, body := cancellationCall(t, s, id, "cancellations", input)
	if code != 200 || cancellationIdentity(t, body).CleanupState != "PENDING" {
		t.Fatal("completion/cleanup conflated")
	}
	for _, tc := range []struct {
		err    error
		status int
	}{{store.ErrTaskNotFound, 404}, {store.ErrCancellationConflict, 409}, {errors.New("private failure detail"), 503}} {
		spy.err = tc.err
		code, body = cancellationCall(t, s, id, "cancellations", input)
		if code != tc.status {
			t.Fatal(code)
		}
		raw, _ := json.Marshal(body)
		if strings.Contains(string(raw), "private") {
			t.Fatal("error detail leaked")
		}
	}
}
func TestCancellationAPIRejectsAmbiguousBodyBeforeCoordinator(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	id := createTestTask(t, s)
	spy := &apiCancellationSpy{}
	if err := s.EnableTaskCancellation(spy); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`null`, `[]`, `{"unknown":"x"}`, `{"idempotency_key":"a","idempotency_key":"b"}`, `{"Idempotency_Key":"a"}`, `{"expected_attempt_id":null}`, `{} {}`, `{"idempotency_key":"` + strings.Repeat("x", 5000) + `"}`} {
		code, _ := cancellationCall(t, s, id, "cancellations", body)
		if code != 400 {
			t.Fatalf("bad body status=%d", code)
		}
	}
	if spy.calls != 0 {
		t.Fatal("malformed body reached cancellation coordinator")
	}
}
func TestCancellationAPIRequiresTaskCancelScopeBeforeBodyAndEffects(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	spy := &apiCancellationSpy{}
	if err := s.EnableTaskCancellation(spy); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("fixture-", 6)
	if err := s.EnableRequestAuth(requestAuthFixture(t, token, "read"), nil); err != nil {
		t.Fatal(err)
	}
	for _, credential := range []string{"", token} {
		r := httptest.NewRequest("POST", "/v1/tasks/task-one/cancellations", nil)
		r.Body = authUnreadBody{t}
		if credential != "" {
			r.Header.Set("Authorization", "Bearer "+credential)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		want := http.StatusUnauthorized
		if credential != "" {
			want = http.StatusForbidden
		}
		if w.Code != want {
			t.Fatal(w.Code)
		}
	}
	if spy.calls != 0 {
		t.Fatal("unauthorized request reached coordinator")
	}
}

func TestCancellationAPIRejectsCleanupWinnerWithoutCreatingNewIntent(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{store.ExecutionOperationCancel, store.ExecutionOperationRelease} {
		t.Run(kind, func(t *testing.T) {
			s := newTestServer(t)
			task := createTestTask(t, s)
			ctx := context.Background()
			_, attempt, err := s.store.StartAttempt(ctx, task, "worker")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = s.store.RecordExecutionHandle(ctx, task, attempt.ID, "k3s", "original-job", "RUNNING"); err != nil {
				t.Fatal(err)
			}
			var op string
			if kind == store.ExecutionOperationCancel {
				op, err = s.store.BeginExecutionOperation(ctx, "original-job", kind, "RUNNING")
			} else {
				admission, e := s.store.BeginExecutionRelease(ctx, task, attempt.ID)
				op, err = admission.OperationID, e
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = s.EnableTaskCancellation(apiCancellationStore{s.store}); err != nil {
				t.Fatal(err)
			}
			code, _ := cancellationCall(t, s, task, "cancellations", `{"expected_attempt_id":"`+attempt.ID+`","idempotency_key":"cleanup-loser"}`)
			if code != http.StatusConflict {
				t.Fatalf("late cancellation status=%d", code)
			}
			if _, err = s.store.GetExecutionMaintenance(ctx, task, attempt.ID); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
				t.Fatal("API loser wrote maintenance", err)
			}
			h, err := s.store.GetExecutionHandle(ctx, attempt.ID)
			if err != nil || h.OperationID != op || h.OperationKind != kind || !h.Unresolved() {
				t.Fatal("API loser changed original owner", h, err)
			}
		})
	}
}
