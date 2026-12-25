package k3s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
	wp "github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

const (
	jobDeadline = `{"failed":1,"conditions":[{"type":"FailureTarget","status":"True","reason":"DeadlineExceeded"},{"type":"Failed","status":"True","reason":"DeadlineExceeded"}]}`
	emptyPods   = `{"kind":"PodList","apiVersion":"v1","metadata":{"resourceVersion":"7"},"items":[]}`
)

// terminalPlatform answers the reads of the platform-terminal proof for the
// pinned Job "job" / "original-job" and Pod "pod" / "original-pod".
type terminalPlatform struct {
	labels    map[string]string
	jobUID    string
	jobStatus string
	jobCode   int
	pods      string
	podsCode  int
	calls     []string
}

func (p *terminalPlatform) roundTrip(r *http.Request) (*http.Response, error) {
	p.calls = append(p.calls, r.Method+" "+r.URL.RequestURI())
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/jobs/job"):
		if p.jobCode == http.StatusNotFound {
			return notFoundFor(r), nil
		}
		if p.jobCode != 0 {
			return ambiguousReply(p.jobCode, `{}`), nil
		}
		labels, _ := json.Marshal(p.labels)
		return ambiguousReply(200, fmt.Sprintf(`{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"job","namespace":"worker","uid":%q,"labels":%s},"status":%s}`, p.jobUID, labels, p.jobStatus)), nil
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods"):
		if p.podsCode != 0 {
			return ambiguousReply(p.podsCode, `{}`), nil
		}
		return ambiguousReply(200, p.pods), nil
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/pod"):
		return notFoundFor(r), nil
	}
	return ambiguousReply(503, `{}`), nil
}

func (p *terminalPlatform) count(part string) int {
	n := 0
	for _, call := range p.calls {
		if strings.Contains(call, part) {
			n++
		}
	}
	return n
}

// terminalFixture is stopFixture on a platform where the Job reached its
// deadline and its Pod is gone.
func terminalFixture(t *testing.T, idle ...bool) (*WorkerCoordinator, *store.Store, store.ExecutionMaintenance, store.ExecutionInput, *terminalPlatform) {
	t.Helper()
	c, db, m, original := stopFixture(t, idle...)
	p := &terminalPlatform{labels: original.labels, jobUID: "original-job", jobStatus: jobDeadline, pods: emptyPods}
	c.runtime.config.HTTPClient.Transport = roundTripFunc(p.roundTrip)
	in, err := db.GetExecutionInput(context.Background(), original.input.Spec.TaskID, original.input.Spec.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	return c, db, m, in, p
}

func podList(items ...string) string {
	return `{"kind":"PodList","apiVersion":"v1","items":[` + strings.Join(items, ",") + `]}`
}

const ownedByJob = `"ownerReferences":[{"kind":"Job","name":"job","uid":"original-job"}]`

func podItem(metadata, status string) string {
	return `{"metadata":{` + metadata + `},"status":{` + status + `}}`
}

func TestPlatformTerminalProof(t *testing.T) {
	t.Parallel()
	other := podItem(`"name":"other","uid":"other-uid","namespace":"worker"`, `"phase":"Running"`)
	owned := func(status string) string {
		return podItem(`"name":"pod","uid":"original-pod","namespace":"worker",`+ownedByJob, status)
	}
	unrelated := make([]string, 0, 12000)
	for i := range cap(unrelated) {
		unrelated = append(unrelated, podItem(fmt.Sprintf(`"name":"other-%d","uid":"other-uid-%d","annotations":{"note":%q}`, i, i, strings.Repeat("n", 64)), `"phase":"Running"`))
	}
	large := podList(unrelated...)
	if len(large) <= maxMutationReplyBytes || len(large) >= maxPodListReplyBytes {
		t.Fatal("large list fixture is not between the bounds", len(large))
	}
	type change func(*terminalPlatform, *store.ExecutionInput)
	status := func(value string) change {
		return func(p *terminalPlatform, _ *store.ExecutionInput) { p.jobStatus = value }
	}
	pods := func(value string) change {
		return func(p *terminalPlatform, _ *store.ExecutionInput) { p.pods = value }
	}
	for name, tc := range map[string]struct {
		change change
		proven bool
	}{
		"deadline-empty-list":        {pods(emptyPods), true},
		"oom-failed-pod":             {pods(podList(owned(`"phase":"Failed","reason":"OOMKilled"`), other)), true},
		"succeeded-pod":              {pods(podList(owned(`"phase":"Succeeded"`))), true},
		"terminal-and-deleting":      {pods(podList(podItem(`"name":"pod","uid":"original-pod","deletionTimestamp":"2026-12-24T00:00:00Z",`+ownedByJob, `"phase":"Failed"`))), true},
		"large-list":                 {pods(large), true},
		"no-pod-pinned":              {func(_ *terminalPlatform, in *store.ExecutionInput) { in.PodName, in.Binding.PodUID = "", "" }, true},
		"explicit-zero-counts":       {status(`{"active":0,"terminating":0,"failed":1,"conditions":[{"type":"Failed","status":"True"}]}`), true},
		"other-kind-same-name-owner": {pods(podList(podItem(`"name":"other","uid":"other-uid","ownerReferences":[{"kind":"StatefulSet","name":"job","uid":"set"}]`, `"phase":"Running"`))), true},
		"no-job-id":                  {func(_ *terminalPlatform, in *store.ExecutionInput) { in.JobID = "" }, false},
		"no-job-uid":                 {func(_ *terminalPlatform, in *store.ExecutionInput) { in.Binding.JobUID = "" }, false},
		"job-uid":                    {func(p *terminalPlatform, _ *store.ExecutionInput) { p.jobUID = "replacement" }, false},
		"spec-label":                 {func(p *terminalPlatform, _ *store.ExecutionInput) { p.labels[controlSpecLabel] = "foreign" }, false},
		"route-label":                {func(p *terminalPlatform, _ *store.ExecutionInput) { p.labels[routeLabelPrefix+"model"] = "foreign" }, false},
		"attempt-label":              {func(p *terminalPlatform, _ *store.ExecutionInput) { p.labels["attempt_id"] = "foreign" }, false},
		"job-absent":                 {func(p *terminalPlatform, _ *store.ExecutionInput) { p.jobCode = 404 }, false},
		"job-error":                  {func(p *terminalPlatform, _ *store.ExecutionInput) { p.jobCode = 500 }, false},
		"no-status":                  {status(`{}`), false},
		"failed-count-only":          {status(`{"failed":1}`), false},
		"failure-target-only":        {status(`{"failed":1,"conditions":[{"type":"FailureTarget","status":"True"}]}`), false},
		"failed-false":               {status(`{"conditions":[{"type":"Failed","status":"False"}]}`), false},
		"failed-unknown":             {status(`{"conditions":[{"type":"Failed","status":"Unknown"}]}`), false},
		"failed-contradiction":       {status(`{"conditions":[{"type":"Failed","status":"True"},{"type":"Failed","status":"False"}]}`), false},
		"complete":                   {status(`{"succeeded":1,"conditions":[{"type":"Complete","status":"True"}]}`), false},
		"complete-and-failed":        {status(`{"conditions":[{"type":"Failed","status":"True"},{"type":"Complete","status":"True"}]}`), false},
		"suspended":                  {status(`{"conditions":[{"type":"Suspended","status":"True"}]}`), false},
		"active":                     {status(`{"active":1,"conditions":[{"type":"Failed","status":"True"}]}`), false},
		"terminating":                {status(`{"terminating":1,"conditions":[{"type":"Failed","status":"True"}]}`), false},
		"malformed-conditions":       {status(`{"conditions":{}}`), false},
		"pod-running":                {pods(podList(owned(`"phase":"Running"`))), false},
		"pod-pending":                {pods(podList(owned(`"phase":"Pending"`))), false},
		"pod-unknown":                {pods(podList(owned(`"phase":"Unknown"`))), false},
		"pod-no-phase":               {pods(podList(owned(``))), false},
		"pod-deleting-running":       {pods(podList(podItem(`"name":"pod","uid":"original-pod","deletionTimestamp":"2026-12-24T00:00:00Z",`+ownedByJob, `"phase":"Running"`))), false},
		"second-owned-pod":           {pods(podList(owned(`"phase":"Failed"`), podItem(`"name":"pod-2","uid":"second-pod",`+ownedByJob, `"phase":"Running"`))), false},
		"orphan-pinned-uid":          {pods(podList(podItem(`"name":"renamed","uid":"original-pod"`, `"phase":"Running"`))), false},
		"orphan-pinned-name":         {pods(podList(podItem(`"name":"pod","uid":"new-uid"`, `"phase":"Running"`))), false},
		"orphan-attempt-label":       {pods(podList(podItem(`"name":"orphan","uid":"orphan-uid","labels":{"attempt_id":"ATTEMPT"}`, `"phase":"Running"`))), false},
		"orphan-job-label":           {pods(podList(podItem(`"name":"orphan","uid":"orphan-uid","labels":{"job-name":"job"}`, `"phase":"Running"`))), false},
		"owner-without-uid":          {pods(podList(podItem(`"name":"pod-2","uid":"second-pod","ownerReferences":[{"kind":"Job","name":"job"}]`, `"phase":"Failed"`))), false},
		"foreign-owner-without-uid":  {pods(podList(podItem(`"name":"pod-2","uid":"second-pod","ownerReferences":[{"kind":"Job","name":"other-job"}]`, `"phase":"Running"`))), false},
		"owner-without-name":         {pods(podList(podItem(`"name":"pod-2","uid":"second-pod","ownerReferences":[{"kind":"Job","uid":"other-job-uid"}]`, `"phase":"Running"`))), false},
		"owner-without-kind":         {pods(podList(podItem(`"name":"pod-2","uid":"second-pod","ownerReferences":[{"name":"job","uid":"original-job"}]`, `"phase":"Running"`))), false},
		"same-name-other-uid-owner":  {pods(podList(podItem(`"name":"pod-2","uid":"second-pod","ownerReferences":[{"kind":"Job","name":"job","uid":"replacement"}]`, `"phase":"Failed"`))), false},
		"item-foreign-namespace":     {pods(podList(podItem(`"name":"other","uid":"other-uid","namespace":"neighbor"`, `"phase":"Failed"`))), false},
		"item-foreign-kind":          {pods(podList(`{"kind":"Job","metadata":{"name":"other","uid":"other-uid"},"status":{"phase":"Failed"}}`)), false},
		"item-no-uid":                {pods(podList(podItem(`"name":"other"`, `"phase":"Failed"`))), false},
		"item-no-name":               {pods(podList(podItem(`"uid":"other-uid"`, `"phase":"Failed"`))), false},
		"item-unreadable-label":      {pods(podList(podItem(`"name":"orphan","uid":"orphan-uid","labels":{"attempt_id":7}`, `"phase":"Running"`))), false},
		"item-null":                  {pods(podList(`null`)), false},
		"item-malformed":             {pods(podList(`{"metadata":[]}`)), false},
		"list-null":                  {pods(`{"kind":"PodList","apiVersion":"v1","items":null}`), false},
		"list-continue":              {pods(`{"kind":"PodList","apiVersion":"v1","metadata":{"continue":"more"},"items":[]}`), false},
		"list-remaining":             {pods(`{"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":1},"items":[]}`), false},
		"list-kind":                  {pods(`{"kind":"NodeList","apiVersion":"v1","items":[]}`), false},
		"list-duplicate-key":         {pods(`{"kind":"PodList","apiVersion":"v1","items":[` + owned(`"phase":"Running"`) + `],"items":[]}`), false},
		"list-error":                 {func(p *terminalPlatform, _ *store.ExecutionInput) { p.podsCode = 500 }, false},
		"list-over-the-larger-bound": {pods(emptyPods + strings.Repeat(" ", maxPodListReplyBytes)), false},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _, in, p := terminalFixture(t, true)
			route, err := c.route(context.Background(), in)
			if err != nil {
				t.Fatal(err)
			}
			tc.change(p, &in)
			p.pods = strings.ReplaceAll(p.pods, "ATTEMPT", in.Spec.AttemptID)
			reason, proven, refused := c.runtime.platformTerminal(context.Background(), in, route)
			if proven != tc.proven || (reason != "" && !proven) {
				t.Errorf("proven=%v reason=%q, want %v", proven, reason, tc.proven)
			}
			if name == "deadline-empty-list" && reason != "DeadlineExceeded" {
				t.Errorf("reason=%q", reason)
			}
			// The reasons an operator acts on, as the runbook lists them, are not mixed up.
			if want := map[string]string{"list-error": "pod-list-unreadable", "list-continue": "pod-list-incomplete", "item-null": "pod-malformed", "same-name-other-uid-owner": "pod-owner-mismatch"}[name]; want != "" && refused != want {
				t.Errorf("refused=%q, want %q", refused, want)
			}
			if p.count("GET ") != len(p.calls) {
				t.Errorf("proof is not read-only: %v", p.calls)
			}
			if strings.HasPrefix(name, "no-job-") && len(p.calls) != 0 {
				t.Errorf("read without a pinned Job: %v", p.calls)
			}
			if tc.proven && (len(p.calls) != 2 || p.calls[0] != "GET /apis/batch/v1/namespaces/worker/jobs/job" || p.calls[1] != "GET /api/v1/namespaces/worker/pods") {
				t.Errorf("calls=%v, want the Job and then the unfiltered Pod list", p.calls)
			}
		})
	}
}

// Without the attempt's frozen route no Job is known to be its own, also not one
// that carries no route label at all.
func TestPlatformTerminalNeedsFrozenRoute(t *testing.T) {
	t.Parallel()
	c, _, _, in, p := terminalFixture(t, true)
	in.Spec.RouteSHA256 = strings.Repeat("9", 64)
	for label := range p.labels {
		if strings.HasPrefix(label, routeLabelPrefix) {
			delete(p.labels, label)
		}
	}
	if _, proven := c.platformTerminal(context.Background(), in); proven || len(p.calls) != 0 {
		t.Fatalf("proven=%v calls=%v", proven, p.calls)
	}
}

// A failed Job whose Pods cannot be cleared is the one refusal an operator has
// to see; it is logged once per attempt and reason.
func TestPlatformTerminalRefusalIsLoggedOnce(t *testing.T) {
	var out bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&out)
	defer log.SetOutput(previous)
	c, _, _, in, p := terminalFixture(t, true)
	p.pods = podList(podItem(`"name":"pod","uid":"original-pod",`+ownedByJob, `"phase":"Running","message":"upstream text"`))
	for range 3 {
		if _, proven := c.platformTerminal(context.Background(), in); proven {
			t.Fatal("running Pod proven terminal")
		}
	}
	p.pods = emptyPods + strings.Repeat(" ", maxPodListReplyBytes)
	for range 2 {
		c.platformTerminal(context.Background(), in)
	}
	p.jobStatus = `{"active":1}`
	c.platformTerminal(context.Background(), in)
	text := out.String()
	if strings.Count(text, "attempt="+in.Spec.AttemptID) != 2 || strings.Count(text, "reason=pod-not-terminal") != 1 || strings.Count(text, "reason=pod-list-oversized") != 1 || strings.Contains(text, "upstream") {
		t.Fatalf("log=%q", text)
	}
}

func terminalAttempt(t *testing.T, db *store.Store, in store.ExecutionInput) (domain.AttemptState, domain.TaskState) {
	t.Helper()
	a, err := db.GetAttempt(context.Background(), in.Spec.TaskID, in.Spec.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	task, err := db.GetTask(context.Background(), in.Spec.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	return a.State, task.State
}

func startTerminalTurn(t *testing.T, db *store.Store, in store.ExecutionInput, state string) {
	t.Helper()
	turn, _, err := db.BeginInitialTurn(context.Background(), in.Spec.TaskID, in.Spec.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if state == "" {
		return
	}
	r := wp.TurnReceipt{Version: 1, Binding: turn.Request.Binding, OperationID: turn.Request.OperationID, Revision: 1, State: state}
	if state == wp.Succeeded {
		zero := 0
		r.ThreadID, r.CommitSHA, r.ValidationExitCode = "thread", strings.Repeat("d", 40), &zero
	} else {
		r.ErrorCode = "validation_failed"
	}
	if err := db.SettleExecutionTurn(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

// sealTerminalResult settles the seal of a succeeded turn; no custody follows.
func sealTerminalResult(t *testing.T, db *store.Store, in store.ExecutionInput) wp.SealedResult {
	t.Helper()
	ctx := context.Background()
	startTerminalTurn(t, db, in, wp.Succeeded)
	seal, _, err := db.BeginExecutionSeal(ctx, in.Spec.TaskID, in.Spec.AttemptID, 1)
	if err != nil {
		t.Fatal(err)
	}
	sealed := wp.SealedResult{Version: 1, Binding: seal.Binding, Revision: 1, TurnID: seal.TurnID, SealID: seal.OperationID, State: wp.Succeeded, ValidationSHA256: in.Spec.ValidationDigest(), Artifact: wp.Artifact{Base: in.Spec.BaseCommit, Result: strings.Repeat("d", 40), ObjectFormat: "sha1", Ref: in.Spec.Branch, SHA256: strings.Repeat("f", 64), Size: 100}}
	if err := db.SettleExecutionSeal(ctx, sealed); err != nil {
		t.Fatal(err)
	}
	return sealed
}

// A pending cancellation settles through maintenance and retained custody
// decides the attempt: neither is observed on the platform at all.
func TestObserveLeavesDecidedAttemptToItsOwnPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t.Run("cancellation", func(t *testing.T) {
		c, db, m, in, p := terminalFixture(t, false)
		if job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); !errors.Is(err, ErrWorkerControl) || len(p.calls) != 0 {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
		if got, err := db.GetCancellation(ctx, m.ID); err != nil || got.State != "REQUESTED" {
			t.Fatalf("maintenance=%+v err=%v", got, err)
		}
	})
	t.Run("custody", func(t *testing.T) {
		c, db, _, in, p := terminalFixture(t, true)
		c.objects = &controllercustody.Store{}
		sealed := sealTerminalResult(t, db, in)
		raw, _ := json.Marshal(controllercustody.Receipt{Version: 1, SpecSHA256: in.Binding.SpecSHA256, Revision: 1, Sealed: sealed})
		if err := db.RecordExecutionCustody(ctx, sealed, "lc-"+wp.Hash(raw)); err != nil {
			t.Fatal(err)
		}
		if job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); err == nil || len(p.calls) != 0 {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
	})
}

// A CREATE whose reply was lost after its Job was pinned is settled by its own
// readback before the proof; the ledger refuses the proof while it is open.
func TestObserveSettlesOpenCreateBeforePlatformTerminal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	open := func(t *testing.T) (*WorkerCoordinator, *store.Store, store.ExecutionInput, *terminalPlatform) {
		c, db, _, in, p := terminalFixture(t, true)
		if _, err := db.BeginExecutionOperation(ctx, "job", store.ExecutionOperationCreate, "RUNNING"); err != nil {
			t.Fatal(err)
		}
		return c, db, in, p
	}
	// onFirstRead runs before the CREATE readback is answered.
	onFirstRead := func(c *WorkerCoordinator, p *terminalPlatform, then func(first bool)) {
		c.runtime.config.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			then(len(p.calls) == 0)
			return p.roundTrip(r)
		})
	}
	t.Run("settled", func(t *testing.T) {
		c, _, in, p := open(t)
		job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID)
		if err != nil || job.State != JobFailed || p.count("GET ") != len(p.calls) {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		c, db, in, p := open(t)
		onFirstRead(c, p, func(first bool) {
			p.jobCode = 0
			if first {
				p.jobCode = 500
			}
		})
		if job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); err == nil || errors.Is(err, store.ErrExecutionProtocolConflict) || len(p.calls) != 1 {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
		if h, err := db.GetExecutionHandle(ctx, in.Spec.AttemptID); err != nil || h.OperationKind != store.ExecutionOperationCreate {
			t.Fatalf("handle=%+v err=%v", h, err)
		}
	})
	t.Run("cancelled-meanwhile", func(t *testing.T) {
		c, db, in, p := open(t)
		var m store.ExecutionMaintenance
		onFirstRead(c, p, func(first bool) {
			if !first {
				return
			}
			var err error
			if m, err = db.RequestTaskCancellation(ctx, in.Spec.TaskID, store.CancellationRequest{ExpectedAttemptID: in.Spec.AttemptID}); err != nil {
				t.Error(err)
			}
		})
		if job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); !errors.Is(err, ErrWorkerControl) || len(p.calls) != 1 {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
		if got, err := db.GetCancellation(ctx, m.ID); err != nil || got.State != "REQUESTED" {
			t.Fatalf("maintenance=%+v err=%v", got, err)
		}
	})
}

// A sealed result that local custody cannot answer for is not known to be lost.
func TestUnreadableCustodyWithholdsPlatformTerminal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c, db, _, in, p := terminalFixture(t, true)
	c.objects = &controllercustody.Store{}
	sealTerminalResult(t, db, in)
	if job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); err != nil || job.State != JobRunning {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	if _, err := db.GetExecutionMaintenance(ctx, in.Spec.TaskID, in.Spec.AttemptID); !errors.Is(err, store.ErrExecutionProtocolNotFound) || p.count("/proxy/") != 0 {
		t.Fatal("custody read failure recorded a lost result", err, p.calls)
	}
}

// A turn that outlived its Job is reported failed from the platform's record,
// without one worker request, also when its unsealed receipt says SUCCEEDED.
func TestObserveFailsAttemptOfPlatformTerminalJob(t *testing.T) {
	t.Parallel()
	failedPod := podList(podItem(`"name":"pod","uid":"original-pod",`+ownedByJob, `"phase":"Failed"`))
	for name, tc := range map[string]struct {
		turn   string
		start  bool
		pods   string
		paused bool
	}{
		"deadline":         {start: true, pods: emptyPods},
		"oom":              {start: true, pods: failedPod},
		"unsealed-success": {start: true, turn: wp.Succeeded, pods: emptyPods},
		"never-started":    {pods: failedPod},
		"intake-paused":    {pods: emptyPods, paused: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c, db, _, in, p := terminalFixture(t, true)
			if tc.start {
				startTerminalTurn(t, db, in, tc.turn)
			}
			if tc.paused {
				c.PauseIntake()
			}
			p.pods = tc.pods
			job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID)
			if err != nil || job.State != JobFailed || job.ID != "job" || job.UID != "original-job" || job.AttemptID != in.Spec.AttemptID {
				t.Fatalf("job=%+v err=%v", job, err)
			}
			if a, task := terminalAttempt(t, db, in); a != domain.AttemptExecutionFailed || task != domain.TaskFailed {
				t.Fatalf("attempt=%s task=%s", a, task)
			}
			if p.count("/proxy/") != 0 || p.count("GET ") != len(p.calls) {
				t.Fatalf("worker or mutation call: %v", p.calls)
			}
			if err := c.MayRelease(ctx, in.Spec.TaskID, in.Spec.AttemptID); err != nil {
				t.Fatal("release refused", err)
			}
			if _, err := c.Collect(ctx, in.Spec.TaskID, in.Spec.AttemptID); err == nil {
				t.Fatal("lost result collected")
			}
		})
	}
}

// Without the proof the observation takes the ordinary path and records
// nothing; a worker's own failure keeps its classification.
func TestObserveWithoutPlatformProofIsUnchanged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*terminalPlatform){
		"running-pod": func(p *terminalPlatform) {
			p.pods = podList(podItem(`"name":"pod","uid":"original-pod",`+ownedByJob, `"phase":"Running"`))
		},
		"list-error": func(p *terminalPlatform) { p.podsCode = 500 },
		"job-error":  func(p *terminalPlatform) { p.jobCode = 500 },
		"job-absent": func(p *terminalPlatform) { p.jobCode = 404 },
		"job-complete": func(p *terminalPlatform) {
			p.jobStatus = `{"succeeded":1,"conditions":[{"type":"Complete","status":"True"}]}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c, db, _, in, p := terminalFixture(t, true)
			startTerminalTurn(t, db, in, "")
			change(p)
			if job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); err == nil {
				t.Fatalf("unproven observation settled: %+v", job)
			}
			if _, err := db.GetExecutionMaintenance(ctx, in.Spec.TaskID, in.Spec.AttemptID); !errors.Is(err, store.ErrExecutionProtocolNotFound) {
				t.Fatal("unproven observation recorded a failure", err)
			}
		})
	}
	t.Run("failed-receipt", func(t *testing.T) {
		ctx := context.Background()
		c, db, _, in, p := terminalFixture(t, true)
		startTerminalTurn(t, db, in, wp.Failed)
		job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID)
		if err != nil || job.State != JobFailed || len(p.calls) != 0 {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
		m, err := db.QueueFailedTurn(ctx, in.Spec.TaskID, in.Spec.AttemptID)
		if err != nil || m.Outcome != "VALIDATION_FAILED" || m.State != "REQUESTED" {
			t.Fatalf("maintenance=%+v err=%v", m, err)
		}
		// Its stop cannot be delivered either; the same proof settles it.
		if err := c.ReconcileMaintenance(ctx, m); err != nil {
			t.Fatal(err)
		}
		if m, err = db.GetCancellation(ctx, m.ID); err != nil || m.State != "SETTLED" || m.Outcome != "VALIDATION_FAILED" || p.count("/proxy/") != 0 {
			t.Fatalf("maintenance=%+v err=%v calls=%v", m, err, p.calls)
		}
	})
}

// A cancellation that waits for a dead worker settles from the platform's
// record. No stop is sent, neither a first one nor one whose fate is unknown.
func TestCancellationSettlesFromPlatformTerminalJob(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"REQUESTED", "SUBMITTING", "UNKNOWN", "NO-POD"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			c, db, m, in, p := terminalFixture(t, state == "NO-POD", state == "NO-POD")
			if state == "NO-POD" {
				// The open operation is why it does not settle as never started.
				if _, err := db.BeginExecutionOperation(ctx, "job", store.ExecutionOperationObserve, "RUNNING"); err != nil {
					t.Fatal(err)
				}
				var err error
				if m, err = db.RequestTaskCancellation(ctx, in.Spec.TaskID, store.CancellationRequest{ExpectedAttemptID: in.Spec.AttemptID}); err != nil {
					t.Fatal(err)
				}
			}
			if state == "SUBMITTING" || state == "UNKNOWN" {
				if _, _, err := db.BeginMaintenanceStop(ctx, m.ID); err != nil {
					t.Fatal(err)
				}
			}
			if state == "UNKNOWN" {
				if err := db.MarkMaintenanceUnknown(ctx, m.ID); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := c.ReconcileMaintenance(ctx, m); err != nil {
					t.Fatal(err)
				}
			}
			got, err := db.GetCancellation(ctx, m.ID)
			if err != nil || got.State != "SETTLED" || got.Outcome != "CANCELLED" || got.StopReceipt != nil {
				t.Fatalf("maintenance=%+v err=%v", got, err)
			}
			if a, task := terminalAttempt(t, db, in); a != domain.AttemptCancelled || task != domain.TaskCancelled {
				t.Fatalf("attempt=%s task=%s", a, task)
			}
			if p.count("/proxy/") != 0 || p.count("GET ") != len(p.calls) {
				t.Fatalf("worker or mutation call: %v", p.calls)
			}
			if err := c.MayRelease(ctx, in.Spec.TaskID, in.Spec.AttemptID); err != nil {
				t.Fatal("release refused", err)
			}
		})
	}
}

// When the ledger refuses the record, nothing falls through to the worker.
func TestPlatformTerminalStoreRefusalSendsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	interrupt := func(p *terminalPlatform, c *WorkerCoordinator, then func()) {
		c.runtime.config.HTTPClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if then != nil && strings.HasSuffix(r.URL.Path, "/pods") {
				then()
				then = nil
			}
			return p.roundTrip(r)
		})
	}
	t.Run("observe", func(t *testing.T) {
		c, db, _, in, p := terminalFixture(t, true)
		interrupt(p, c, func() { startTerminalTurn(t, db, in, "") })
		job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID)
		if !errors.Is(err, store.ErrExecutionProtocolConflict) || job.State != "" || p.count("/proxy/") != 0 {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
		if job, err = c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); err != nil || job.State != JobFailed {
			t.Fatalf("next pass did not prove again: %+v %v", job, err)
		}
	})
	t.Run("observe-cancelled-meanwhile", func(t *testing.T) {
		c, db, _, in, p := terminalFixture(t, true)
		startTerminalTurn(t, db, in, "")
		interrupt(p, c, func() {
			if _, err := db.RequestTaskCancellation(ctx, in.Spec.TaskID, store.CancellationRequest{ExpectedAttemptID: in.Spec.AttemptID}); err != nil {
				t.Error(err)
			}
		})
		job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID)
		if err != nil || job.State != JobCancelled || p.count("/proxy/") != 0 {
			t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
		}
	})
	t.Run("observe-settled-meanwhile", func(t *testing.T) {
		c, db, _, in, p := terminalFixture(t, true)
		startTerminalTurn(t, db, in, "")
		interrupt(p, c, func() {
			m, err := db.RequestTaskCancellation(ctx, in.Spec.TaskID, store.CancellationRequest{ExpectedAttemptID: in.Spec.AttemptID})
			if err == nil {
				err = db.RecordMaintenanceAbsence(ctx, m.ID, in.Binding)
			}
			if err != nil {
				t.Error(err)
			}
		})
		if job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID); !errors.Is(err, ErrWorkerControl) || job.State != "" || p.count("/proxy/") != 0 {
			t.Fatalf("another proof reported as this one: job=%+v err=%v calls=%v", job, err, p.calls)
		}
	})
	t.Run("maintenance", func(t *testing.T) {
		c, db, m, in, p := terminalFixture(t, false)
		// Bind the handle to another Job: the ledger cannot attribute the proof.
		h, err := db.GetExecutionHandle(ctx, in.Spec.AttemptID)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.BindExecutionOperationTarget(ctx, in.Spec.AttemptID, h.OperationID, "another-job"); err != nil {
			t.Fatal(err)
		}
		if err := c.ReconcileMaintenance(ctx, m); !errors.Is(err, store.ErrExecutionProtocolConflict) || p.count("/proxy/") != 0 {
			t.Fatalf("err=%v calls=%v", err, p.calls)
		}
		if got, err := db.GetCancellation(ctx, m.ID); err != nil || got.State != "REQUESTED" || got.StopRequest != nil {
			t.Fatalf("maintenance=%+v err=%v", got, err)
		}
	})
}
