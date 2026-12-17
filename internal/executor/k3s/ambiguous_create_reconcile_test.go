package k3s

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"
)

// ambiguousCreateServer loses the response of the Job POST. The Job exists
// only after that POST and only when accepted is set; attempt is the owner
// label it then carries.
type ambiguousCreateServer struct {
	accepted bool
	attempt  string
	created  bool
	posts    int
	gets     int
}

func (s *ambiguousCreateServer) roundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPost {
		s.posts++
		s.created = s.accepted
		return nil, io.ErrUnexpectedEOF
	}
	s.gets++
	if !s.created {
		return notFoundFor(r), nil
	}
	body := fmt.Sprintf(`{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":%q,"uid":"uid","labels":{"task_id":"task","attempt_id":%q,"executor":"k3s"}},"status":{"active":1}}`, jobName("task", "attempt"), s.attempt)
	return ambiguousReply(200, body), nil
}

func TestAmbiguousCreateIsReconciledByObservingTheDeterministicJob(t *testing.T) {
	t.Parallel()
	server := &ambiguousCreateServer{accepted: true, attempt: "attempt"}
	handles := &fakeHandles{}
	e := New(ambiguousRuntime(server.roundTrip), handles)
	request := JobRequest{TaskID: "task", AttemptID: "attempt"}
	if _, err := e.CreateJob(context.Background(), request); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
	}
	if got, want := handles.handles["attempt"].ExternalID, jobName("task", "attempt"); got != want {
		t.Fatalf("persisted external identity = %q, want the deterministic Job name %q", got, want)
	}
	getsBefore := server.gets
	job, err := e.Reconcile(context.Background(), "attempt")
	if err != nil || job.State != JobRunning {
		t.Fatalf("Reconcile() = (%+v, %v), want the accepted Job observed RUNNING", job, err)
	}
	if server.gets == getsBefore {
		t.Fatal("Reconcile() did not query the Job")
	}
	if server.posts != 1 {
		t.Fatalf("POST submissions = %d, want 1", server.posts)
	}
	if state := handles.handles["attempt"].State; state != string(HandleRunning) {
		t.Fatalf("handle state after reconciliation = %s, want RUNNING", state)
	}
}

func TestAmbiguousCreateWithoutJobStaysUnknownAndIsNotResubmitted(t *testing.T) {
	t.Parallel()
	server := &ambiguousCreateServer{accepted: false}
	handles := &fakeHandles{}
	e := New(ambiguousRuntime(server.roundTrip), handles)
	request := JobRequest{TaskID: "task", AttemptID: "attempt"}
	if _, err := e.CreateJob(context.Background(), request); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
	}
	if _, err := e.Reconcile(context.Background(), "attempt"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("Reconcile() error = %v, want ErrUnknown while no Job is observable", err)
	}
	if _, err := e.CreateJob(context.Background(), request); !errors.Is(err, ErrUnknownUnresolved) {
		t.Fatalf("second CreateJob() error = %v, want ErrUnknownUnresolved", err)
	}
	if server.posts != 1 {
		t.Fatalf("POST submissions = %d, want 1", server.posts)
	}
	if state := handles.handles["attempt"].State; state != string(HandleUnknown) {
		t.Fatalf("handle state = %s, want UNKNOWN", state)
	}
}

func TestAmbiguousCreateDoesNotAdoptAJobOwnedByAnotherAttempt(t *testing.T) {
	t.Parallel()
	server := &ambiguousCreateServer{accepted: true, attempt: "someone-else"}
	handles := &fakeHandles{}
	e := New(ambiguousRuntime(server.roundTrip), handles)
	if _, err := e.CreateJob(context.Background(), JobRequest{TaskID: "task", AttemptID: "attempt"}); !errors.Is(err, ErrUnknown) {
		t.Fatalf("CreateJob() error = %v, want ErrUnknown", err)
	}
	if _, err := e.Reconcile(context.Background(), "attempt"); err == nil {
		t.Fatal("Reconcile() adopted a Job whose ownership labels name another attempt")
	}
	if state := handles.handles["attempt"].State; state != string(HandleUnknown) {
		t.Fatalf("handle state = %s, want UNKNOWN", state)
	}
}
