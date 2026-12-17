package k3s

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// setHandle rewrites the fixture's handle, as a raw writer would, into the given
// shape.
func (f *protocolFixture) setHandle(t *testing.T, state, opID, opKind string) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", f.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE execution_handles SET state = ?, op_id = ?, op_kind = ? WHERE attempt_id = ?`, state, opID, opKind, f.attempt); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	db, err := store.Open(f.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f.db = db
}

type entryPoint struct {
	name string
	call func(e *Executor, f protocolFixture, request JobRequest) error
}

func entryPoints() []entryPoint {
	return []entryPoint{
		{"observe", func(e *Executor, f protocolFixture, _ JobRequest) error {
			_, err := e.Observe(context.Background(), f.attempt)
			return err
		}},
		{"reconcile", func(e *Executor, f protocolFixture, _ JobRequest) error {
			_, err := e.Reconcile(context.Background(), f.attempt)
			return err
		}},
		{"collect_result", func(e *Executor, _ protocolFixture, _ JobRequest) error {
			_, err := e.CollectResult(context.Background(), "job")
			return err
		}},
		{"send_message_for_attempt", func(e *Executor, f protocolFixture, _ JobRequest) error {
			return e.SendMessageForAttempt(context.Background(), f.attempt, "continue")
		}},
		{"send_message", func(e *Executor, _ protocolFixture, _ JobRequest) error {
			return e.SendMessage(context.Background(), "job", "continue")
		}},
		{"cancel", func(e *Executor, _ protocolFixture, _ JobRequest) error {
			return e.Cancel(context.Background(), "job")
		}},
	}
}

// TestReleasedHandleIsTerminalForEveryExecutorEntryPoint calls every executor
// entry point on a RELEASED handle. None may submit anything, read the cluster
// or move the handle, across a database reopen.
func TestReleasedHandleIsTerminalForEveryExecutorEntryPoint(t *testing.T) {
	t.Parallel()
	for _, point := range entryPoints() {
		t.Run(point.name, func(t *testing.T) {
			f := newProtocolFixture(t)
			f.setHandle(t, store.ExecutionHandleReleased, "", "")
			var requests atomic.Int32
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				requests.Add(1)
				switch {
				case r.Method == http.MethodPost:
					return ambiguousReply(200, `{"thread_id":"t","events":[]}`), nil
				case strings.Contains(r.URL.Path, "/pods"):
					return ambiguousReply(200, podListBody(f)), nil
				}
				return ambiguousReply(200, f.jobBody(nil)), nil
			})
			e := New(runtime, f.db)
			err := point.call(e, f, JobRequest{})
			f.reopen(t)
			err2 := point.call(New(runtime, f.db), f, JobRequest{})
			handle := f.handle(t)
			if err == nil || err2 == nil || requests.Load() != 0 || handle.State != store.ExecutionHandleReleased || handle.Unresolved() {
				t.Fatalf("%s on a RELEASED handle: errors=%v/%v cluster requests=%d handle=%s/%s", point.name, err, err2, requests.Load(), handle.State, handle.OperationKind)
			}
		})
	}
}

func TestCreateJobIsRefusedForAnAttemptWhoseReleaseCompleted(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, f *protocolFixture, request JobRequest){
		"released_handle": func(t *testing.T, f *protocolFixture, request JobRequest) {
			if _, err := f.db.BeginExecutionRelease(context.Background(), request.TaskID, request.AttemptID); err != nil {
				t.Fatal(err)
			}
			if err := f.db.EndExecutionRelease(context.Background(), request.TaskID, request.AttemptID); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, release := range cases {
		t.Run(name, func(t *testing.T) {
			f := newProtocolFixture(t)
			request := f.createFixture(t)
			release(t, &f, request)
			posts := 0
			runtime := productionRuntime(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodGet {
					return notFoundFor(r), nil
				}
				posts++
				return createdReply(t, r)
			})
			f.reopen(t)
			job, err := New(runtime, f.db).CreateJob(context.Background(), request)
			if err == nil || posts != 0 || job.ID != "" {
				t.Fatalf("CreateJob() after a completed release = (%+v, %v) with %d POSTs, want a refusal", job, err, posts)
			}
			if !errors.Is(err, store.ErrExecutionReleased) {
				t.Fatalf("CreateJob() = %v, want ErrExecutionReleased", err)
			}
		})
	}
}

func TestEveryStringEventIsValidated(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		events string
		valid  bool
	}{
		"null_element":        {`[null]`, false},
		"null_among_strings":  {`["a",null,"b"]`, false},
		"empty_string":        {`[""]`, false},
		"number_element":      {`[1]`, false},
		"object_element":      {`[{}]`, false},
		"nested_array":        {`[["a"]]`, false},
		"boolean_element":     {`[false]`, false},
		"strings":             {`["turn/started","turn/completed"]`, true},
		"empty_array":         {`[]`, true},
		"unicode_escaped_nul": {`["\u0000"]`, true},
		// encoding/json folds key case: the last of two spellings would win.
		"case_aliased_events": {`{},"EVENTS":[]`, false},
	}
	for name, tc := range cases {
		t.Run("message/"+name, func(t *testing.T) {
			f := newProtocolFixture(t)
			posts := 0
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				switch {
				case r.Method == http.MethodPost:
					posts++
					return ambiguousReply(200, `{"thread_id":"thread","events":`+tc.events+`}`), nil
				case strings.Contains(r.URL.Path, "/pods"):
					return ambiguousReply(200, podListBody(f)), nil
				}
				return ambiguousReply(200, f.jobBody(nil)), nil
			})
			first := New(runtime, f.db).SendMessageForAttempt(context.Background(), f.attempt, "continue")
			f.reopen(t)
			second := New(runtime, f.db).SendMessageForAttempt(context.Background(), f.attempt, "continue")
			handle := f.handle(t)
			if tc.valid {
				if first != nil || second != nil || handle.Unresolved() || posts != 2 {
					t.Fatalf("a valid acknowledgment was refused: %v/%v %+v POSTs=%d", first, second, handle, posts)
				}
				return
			}
			if !errors.Is(first, store.ErrContinuationDeliveryUnknown) || second == nil || !handle.Unresolved() || posts != 1 {
				t.Fatalf("an invalid element settled the message: first=%v second=%v handle=%s/%s POSTs=%d", first, second, handle.State, handle.OperationKind, posts)
			}
		})
		t.Run("result/"+name, func(t *testing.T) {
			f := newProtocolFixture(t)
			runtime := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/result"):
					return ambiguousReply(200, `{"thread_id":"thread","events":`+tc.events+`,"commit_sha":"0123456789abcdef0123456789abcdef01234567"}`), nil
				case strings.Contains(r.URL.Path, "/pods"):
					return ambiguousReply(200, podListBody(f)), nil
				}
				return ambiguousReply(200, f.jobBody(nil)), nil
			})
			_, err := New(runtime, f.db).CollectResult(context.Background(), "job")
			handle := f.handle(t)
			if tc.valid {
				if err != nil || handle.State != string(HandleSucceeded) {
					t.Fatalf("a valid result was refused: %v %s", err, handle.State)
				}
				return
			}
			if !errors.Is(err, ErrResultProtocol) || handle.State == string(HandleSucceeded) {
				t.Fatalf("an invalid element completed the attempt: err=%v state=%s", err, handle.State)
			}
		})
	}
}

// A DELETE is submitted once per intent: while a listed object is still being
// terminated the loop only reads.
func TestDrainDeletesEachPodUIDOnceAndOnlyPolls(t *testing.T) {
	t.Parallel()
	var deletes, lists atomic.Int32
	rt := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch r.Method {
		case http.MethodPatch:
			return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
		case http.MethodDelete:
			if deletes.Add(1) > 1 {
				return ambiguousReply(500, `{}`), nil
			}
			return ambiguousReply(200, statusSuccess("pod", "uid")), nil
		}
		// The Pod stays listed (terminating) for three listings, then goes.
		if lists.Add(1) > 3 {
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
		}
		return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","namespace":"default","uid":"uid"},"spec":{"nodeName":"node"},"status":{"phase":"Running"}}]}`), nil
	})
	rt.config.DrainPollInterval = time.Millisecond
	rt.config.DrainTimeout = time.Second
	if err := rt.Drain(context.Background(), "node"); err != nil {
		t.Fatalf("Drain() = %v, want the termination observed", err)
	}
	if deletes.Load() != 1 {
		t.Fatalf("Pod DELETE submissions = %d, want 1 per UID per intent", deletes.Load())
	}
}

func TestCleanupDeletesEachPodUIDOnceAndOnlyPolls(t *testing.T) {
	t.Parallel()
	job := jobName("task", "attempt")
	var podDeletes, listings atomic.Int32
	jobDeleted := false
	rt := ambiguousRuntime(func(r *http.Request) (*http.Response, error) {
		switch {
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/jobs/"):
			jobDeleted = true
			return ambiguousReply(200, statusSuccess(job, "job-uid")), nil
		case r.Method == http.MethodDelete:
			if podDeletes.Add(1) > 1 {
				return ambiguousReply(500, `{}`), nil
			}
			return ambiguousReply(200, statusSuccess("pod", "pod-uid")), nil
		case strings.Contains(r.URL.Path, "/pods"):
			if listings.Add(1) > 3 {
				return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
			}
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"pod","uid":"pod-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":"`+job+`","uid":"job-uid"}]}}]}`), nil
		case jobDeleted:
			return notFoundFor(r), nil
		}
		return ambiguousReply(200, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"`+job+`","uid":"job-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}}}`), nil
	})
	rt.config.DrainPollInterval = time.Millisecond
	rt.config.DrainTimeout = time.Second
	if err := rt.CleanupExecution(context.Background(), "task", "attempt"); err != nil {
		t.Fatalf("CleanupExecution() = %v, want the termination observed", err)
	}
	if podDeletes.Load() != 1 {
		t.Fatalf("Pod DELETE submissions = %d, want 1 per UID per intent", podDeletes.Load())
	}
}
