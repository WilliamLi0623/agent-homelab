package k3s

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func podListBody(f protocolFixture) string {
	return `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"` + f.task + `","attempt_id":"` + f.attempt + `","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"job","uid":"original-uid"}]}}]}`
}

// legacyUnknown rewrites the handle into the durable shape a pre-migration-20
// UNKNOWN row has after the upgrade: state UNKNOWN, no operation identity.
func (f *protocolFixture) legacyUnknown(t *testing.T) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE execution_handles SET state = 'UNKNOWN', op_id = '', op_kind = '' WHERE attempt_id = ?`, f.attempt); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f.db = db
}

func TestLegacyUnknownIsNotSettledByObservingTheJob(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	f.legacyUnknown(t)
	posts := 0
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodPost:
			posts++
			return ambiguousReply(200, `{"thread_id":"t","events":[{}]}`), nil
		case strings.Contains(r.URL.Path, "/pods"):
			return ambiguousReply(200, podListBody(f)), nil
		}
		return ambiguousReply(200, f.jobBody(nil)), nil
	})
	ctx := context.Background()
	e := New(runtime, f.db)
	_, reconcileErr := e.Reconcile(ctx, f.attempt)
	sendErr := e.SendMessageForAttempt(ctx, f.attempt, "the lost continuation")
	cancelErr := e.Cancel(ctx, "job")
	handle := f.handle(t)
	if reconcileErr == nil || !handle.Unresolved() || handle.State != string(HandleUnknown) || posts != 0 || sendErr == nil || cancelErr == nil {
		t.Fatalf("a legacy UNKNOWN was reopened: reconcile=%v state=%s send=%v cancel=%v POSTs=%d; want it to stay UNKNOWN", reconcileErr, handle.State, sendErr, cancelErr, posts)
	}
}

func TestUnknownOperationKindIsNeverSettledByObservation(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	if _, err := f.db.BeginExecutionOperation(context.Background(), "job", "SOMETHING_ELSE", string(HandleRunning)); err != nil {
		t.Fatal(err)
	}
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		return ambiguousReply(200, f.jobBody(nil)), nil
	})
	if _, err := New(runtime, f.db).Reconcile(context.Background(), f.attempt); err == nil {
		t.Fatal("Reconcile() settled an operation of an unrecognized kind")
	}
	if handle := f.handle(t); !handle.Unresolved() {
		t.Fatalf("handle = %+v, want the unrecognized operation to stay unresolved", handle)
	}
}

func TestAMalformedMessageAcknowledgmentKeepsTheFence(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"empty": "", "invalid_json": "broken", "null": `null`, "empty_object": `{}`,
		"missing_events": `{"thread_id":"t"}`, "missing_thread": `{"events":[{}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newProtocolFixture(t)
			posts := 0
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodPost:
					posts++
					return ambiguousReply(200, body), nil
				case strings.Contains(r.URL.Path, "/pods"):
					return ambiguousReply(200, podListBody(f)), nil
				}
				return ambiguousReply(200, f.jobBody(nil)), nil
			})
			e := New(runtime, f.db)
			first := e.SendMessageForAttempt(context.Background(), f.attempt, "continue")
			second := e.SendMessageForAttempt(context.Background(), f.attempt, "continue")
			third := e.SendMessage(context.Background(), "job", "continue")
			handle := f.handle(t)
			if first == nil || second == nil || third == nil || !handle.Unresolved() || posts != 1 {
				t.Fatalf("a malformed acknowledgment released the fence: first=%v second=%v third=%v state=%s POSTs=%d; want UNKNOWN and one POST", first, second, third, handle.State, posts)
			}
			if !errors.Is(first, store.ErrContinuationDeliveryUnknown) {
				t.Fatalf("first = %v, want an unknown delivery", first)
			}
		})
	}
}

func TestAMeaningfulMessageAcknowledgmentReleasesTheFence(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	posts := 0
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodPost:
			posts++
			return ambiguousReply(200, `{"thread_id":"thread","events":["turn/completed"]}`), nil
		case strings.Contains(r.URL.Path, "/pods"):
			return ambiguousReply(200, podListBody(f)), nil
		}
		return ambiguousReply(200, f.jobBody(nil)), nil
	})
	e := New(runtime, f.db)
	for i := 0; i < 2; i++ {
		if err := e.SendMessageForAttempt(context.Background(), f.attempt, "continue"); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if handle := f.handle(t); handle.Unresolved() || posts != 2 {
		t.Fatalf("handle = %+v, POSTs=%d; want two acknowledged deliveries and a resolved handle", handle, posts)
	}
}

func TestAnIdentityFreeCreationReplyKeepsTheIntentUnknown(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"empty": "", "empty_object": `{}`, "null": `null`,
		"foreign_name": `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"unrelated-job","uid":"uid-1"}}`,
		"missing_uid":  `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"NAME"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newProtocolFixture(t)
			request := f.createFixture(t)
			posts := 0
			runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					return notFoundFor(r), nil
				}
				posts++
				return ambiguousReply(201, strings.ReplaceAll(body, "NAME", jobName(request.TaskID, request.AttemptID))), nil
			})
			_, err := New(runtime, f.db).CreateJob(context.Background(), request)
			handle, readErr := f.db.GetExecutionHandle(context.Background(), request.AttemptID)
			if !errors.Is(err, ErrUnknown) || readErr != nil || !handle.Unresolved() || handle.OperationKind != store.ExecutionOperationCreate {
				t.Fatalf("an identity-free reply settled the creation: error=%v handle=%+v (%v) POSTs=%d; want UNKNOWN CREATE", err, handle, readErr, posts)
			}
		})
	}
}

func TestACompleteCreationReplyResolvesTheIntent(t *testing.T) {
	t.Parallel()
	f := newProtocolFixture(t)
	request := f.createFixture(t)
	runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return notFoundFor(r), nil
		}
		labels := routeLabels(*request.Route)
		labels["task_id"], labels["attempt_id"], labels["executor"] = request.TaskID, request.AttemptID, executorName
		reply := map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": jobName(request.TaskID, request.AttemptID), "uid": "created-uid", "labels": labels}}
		return ambiguousReply(201, mustJSON(t, reply)), nil
	})
	job, err := New(runtime, f.db).CreateJob(context.Background(), request)
	if err != nil || job.State != JobPending {
		t.Fatalf("CreateJob() = (%+v, %v), want a created Job", job, err)
	}
	if handle, err := f.db.GetExecutionHandle(context.Background(), request.AttemptID); err != nil || handle.Unresolved() || handle.State != string(HandleCreated) {
		t.Fatalf("handle = %+v, %v; want a resolved CREATED handle", handle, err)
	}
}

func TestVerifyNodeRemovedOnlyObserves(t *testing.T) {
	t.Parallel()
	gets, deletes := 0, 0
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			gets++
			if gets > 2 {
				return notFoundFor(r), nil
			}
			return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"}}`), nil
		}
		deletes++
		return ambiguousReply(200, `{}`), nil
	})
	runtime.config.DrainPollInterval = time.Millisecond
	runtime.config.DrainTimeout = time.Second
	if err := runtime.VerifyNodeRemoved(context.Background(), "node"); err != nil {
		t.Fatalf("VerifyNodeRemoved() = %v, want the removal observed", err)
	}
	if deletes != 0 || gets < 3 {
		t.Fatalf("verification submitted %d DELETEs across %d GETs, want 0 and a polling observation", deletes, gets)
	}
}

func TestVerifyNodeRemovedTimesOutWithoutDeleting(t *testing.T) {
	t.Parallel()
	deletes := 0
	runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"}}`), nil
		}
		deletes++
		return ambiguousReply(200, `{}`), nil
	})
	runtime.config.DrainPollInterval = time.Millisecond
	runtime.config.DrainTimeout = 50 * time.Millisecond
	if err := runtime.VerifyNodeRemoved(context.Background(), "node"); !errors.Is(err, ErrNodeStillPresent) {
		t.Fatalf("VerifyNodeRemoved() = %v, want ErrNodeStillPresent", err)
	}
	if deletes != 0 {
		t.Fatalf("DELETE submissions = %d, want 0", deletes)
	}
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}
