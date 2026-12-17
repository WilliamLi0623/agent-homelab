package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/executor/k3s"
	"github.com/WilliamLi0623/agent-homelab/internal/orchestrator"
)

// p18Capacity is a scripted capacity fake that counts releases.
type p18Capacity struct{ releases atomic.Int32 }

func (c *p18Capacity) Create(_ context.Context, r orchestrator.ClaimRequest) (orchestrator.Claim, error) {
	return orchestrator.Claim{ID: r.AttemptID, TaskID: r.TaskID, AttemptID: r.AttemptID, VMID: 3000, Generation: "gen-p18", KubeNode: "fake-node"}, nil
}
func (c *p18Capacity) Release(context.Context, orchestrator.Claim) error {
	c.releases.Add(1)
	return nil
}

// p18CancelRuntime is a scripted K3s runtime. When entered/resume are set,
// CreateJob announces it is in flight and blocks until resumed, so a cancel can
// be issued while the dispatch is mid-submission.
type p18CancelRuntime struct {
	entered, resume chan struct{}
	creates         atomic.Int32
	cancels         atomic.Int32
}

func (r *p18CancelRuntime) CreateJob(_ context.Context, q k3s.JobRequest) (k3s.Job, error) {
	if r.entered != nil {
		close(r.entered)
		<-r.resume
	}
	r.creates.Add(1)
	return k3s.Job{ID: "job-" + q.AttemptID, TaskID: q.TaskID, AttemptID: q.AttemptID, State: k3s.JobRunning}, nil
}
func (r *p18CancelRuntime) Observe(_ context.Context, id, taskID, attemptID string) (k3s.Job, error) {
	return k3s.Job{ID: id, TaskID: taskID, AttemptID: attemptID, State: k3s.JobRunning}, nil
}
func (r *p18CancelRuntime) SendMessage(context.Context, string, string, string, string) error {
	return nil
}
func (r *p18CancelRuntime) Cancel(context.Context, string, string, string) error {
	r.cancels.Add(1)
	return nil
}
func (r *p18CancelRuntime) CollectResult(context.Context, string, string, string) (k3s.Result, error) {
	return k3s.Result{}, nil
}

// p18CancelFixture wires the real Broker, Executor and Store behind the HTTP
// server with the scripted capacity and runtime above.
func p18CancelFixture(t *testing.T) (*Server, *p18Capacity, *p18CancelRuntime, string, string) {
	t.Helper()
	server, database, _ := p18Server(t, nil)
	capacity, runtime := &p18Capacity{}, &p18CancelRuntime{}
	server.dispatcher = orchestrator.New(capacity, k3s.New(runtime, database))
	taskID := createTestTask(t, server)
	return server, capacity, runtime, taskID, startIntegrationAttempt(t, server, taskID)
}

// P18 cell B3b, cancellation DURING EXECUTION: the Job is running on a claimed
// worker when the task is cancelled. Cancelling must stop the Job and release
// the claim.
//
// KNOWN DEFECT P18-D5 (with the D1 capacity leak): cancelTask only flips the
// task row. No executor cancel and no claim release ever happens, so the Job
// keeps running on the claimed worker.
func TestP18CancelDuringExecutionStopsTheRunningJobAndReleasesTheClaim(t *testing.T) {
	t.Parallel()
	p18KnownDefect(t, "P18-D5")
	server, capacity, runtime, taskID, attemptID := p18CancelFixture(t)
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/dispatch", p18DispatchBody(attemptID, "go", "test")); recorder.Code != http.StatusAccepted {
		t.Fatalf("dispatch status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/cancel", ""); recorder.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if runtime.creates.Load() != 1 {
		t.Fatalf("setup: job creates = %d, want 1", runtime.creates.Load())
	}
	if runtime.cancels.Load() == 0 || capacity.releases.Load() == 0 {
		t.Fatalf("cancel returned 200 with job creates=%d executor cancels=%d claim releases=%d; the running Job was never stopped", runtime.creates.Load(), runtime.cancels.Load(), capacity.releases.Load())
	}
}

// P18 cell B3a, cancellation DURING DISPATCH: the task is cancelled while the
// Job submission is in flight. When the submission lands, the Job must not be
// left running on a claimed worker: it must be cancelled and the claim released.
//
// KNOWN DEFECT P18-D5 (with the D1 capacity leak): the dispatch completes after
// the cancel (see also D4), and nothing cancels the Job or releases the claim.
func TestP18CancelDuringDispatchStopsTheJobAndReleasesTheClaim(t *testing.T) {
	t.Parallel()
	p18KnownDefect(t, "P18-D5")
	server, capacity, runtime, taskID, attemptID := p18CancelFixture(t)
	runtime.entered, runtime.resume = make(chan struct{}), make(chan struct{})
	done := make(chan int, 1)
	go func() {
		done <- p18Post(server, "/v1/tasks/"+taskID+"/dispatch", p18DispatchBody(attemptID, "go", "test")).Code
	}()
	select {
	case <-runtime.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch never reached the runtime")
	}
	if recorder := p18Post(server, "/v1/tasks/"+taskID+"/cancel", ""); recorder.Code != http.StatusOK {
		t.Fatalf("cancel status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	close(runtime.resume)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("dispatch did not finish")
	}
	if runtime.creates.Load() != 1 {
		t.Fatalf("setup: job creates = %d, want 1", runtime.creates.Load())
	}
	if runtime.cancels.Load() == 0 || capacity.releases.Load() == 0 {
		t.Fatalf("task cancelled mid-dispatch: job creates=%d executor cancels=%d claim releases=%d; the Job that landed after the cancel was never stopped", runtime.creates.Load(), runtime.cancels.Load(), capacity.releases.Load())
	}
}
