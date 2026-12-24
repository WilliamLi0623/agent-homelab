package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// pinnedCleanupServer serves the Job and the pinned Pod of one attempt.
// vanishAtRead removes the Pod right after the pinned GET with that number was
// answered, so the list of the same snapshot is complete and empty.
type pinnedCleanupServer struct {
	pin store.ExecutionInput

	jobGone, podGone, hidden bool
	vanishAtRead             int
	extraPodUID              string // listed besides the pinned Pod when set

	podReads, lists, emptyLists, jobDeletes, podDeletes int
	// incoherent: the last pinned GET raced the removal; deletedOnRace: a Job
	// DELETE was sent on such a snapshot.
	incoherent, deletedOnRace bool
}

func newPinnedCleanupServer() *pinnedCleanupServer {
	launch := controlLaunch(controlEvidenceRoute())
	digest, _ := launch.Spec.Digest()
	in := store.ExecutionInput{Spec: launch.Spec, Revision: 1, JobID: jobName(launch.Spec.TaskID, launch.Spec.AttemptID), PodName: "pod-original"}
	in.Binding.SpecSHA256, in.Binding.JobUID, in.Binding.PodUID = digest, "job-uid", "pod-uid"
	return &pinnedCleanupServer{pin: in}
}

func (s *pinnedCleanupServer) pod(uid string) map[string]any {
	return map[string]any{"kind": "Pod", "apiVersion": "v1", "metadata": map[string]any{"name": s.pin.PodName, "uid": uid, "labels": s.labels(), "ownerReferences": []any{map[string]any{"kind": "Job", "name": s.pin.JobID, "uid": "job-uid"}}}}
}

func (s *pinnedCleanupServer) labels() map[string]string {
	return map[string]string{"task_id": s.pin.Spec.TaskID, "attempt_id": s.pin.Spec.AttemptID, "executor": executorName, controlSpecLabel: controlDigestLabel(s.pin.Binding.SpecSHA256)}
}

func (s *pinnedCleanupServer) roundTrip(r *http.Request) (*http.Response, error) {
	reply := func(value any) (*http.Response, error) {
		raw, err := json.Marshal(value)
		return ambiguousReply(200, string(raw)), err
	}
	job := strings.Contains(r.URL.Path, "/jobs/")
	switch {
	case r.Method == http.MethodDelete && job:
		s.jobDeletes++
		s.deletedOnRace = s.deletedOnRace || s.incoherent
		s.jobGone = true
		return ambiguousReply(200, statusSuccess(s.pin.JobID, "job-uid")), nil
	case r.Method == http.MethodDelete:
		s.podDeletes++
		return ambiguousReply(200, statusSuccess(s.pin.PodName, "pod-uid")), nil
	case job && s.jobGone:
		return notFoundFor(r), nil
	case job:
		return reply(map[string]any{"kind": "Job", "apiVersion": "batch/v1", "metadata": map[string]any{"name": s.pin.JobID, "uid": "job-uid", "labels": s.labels()}})
	case strings.HasSuffix(r.URL.Path, "/pods"):
		s.lists++
		items := []any{}
		if !s.podGone && !s.hidden {
			items = append(items, s.pod("pod-uid"))
		}
		if s.extraPodUID != "" {
			items = append(items, s.pod(s.extraPodUID))
		}
		if len(items) == 0 {
			s.emptyLists++
		}
		return reply(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": items})
	}
	s.podReads++
	s.incoherent = false
	if s.podGone {
		return notFoundFor(r), nil
	}
	if s.podReads == s.vanishAtRead {
		s.podGone, s.incoherent = true, true
	}
	return reply(s.pod("pod-uid"))
}

func (s *pinnedCleanupServer) cleanup(timeout time.Duration) error {
	runtime := ambiguousRuntime(s.roundTrip)
	runtime.config.DrainPollInterval = time.Millisecond
	runtime.config.DrainTimeout = timeout
	return runtime.CleanupExecutionPinned(context.Background(), s.pin, nil)
}

func TestPinnedCleanupToleratesPodVanishingBetweenGetAndList(t *testing.T) {
	t.Parallel()
	for name, vanishAtRead := range map[string]int{"before the Job deletion": 1, "in the first poll": 2, "in a later poll": 4} {
		t.Run(name, func(t *testing.T) {
			s := newPinnedCleanupServer()
			s.vanishAtRead = vanishAtRead
			if err := s.cleanup(10 * time.Second); err != nil {
				t.Fatalf("cleanup error = %v, want nil once both reads prove the Pod absent", err)
			}
			// Absence needs a later snapshot in which the pinned GET is
			// NotFound as well: the racing one is never accepted.
			if s.podReads <= vanishAtRead || s.emptyLists < 2 {
				t.Fatalf("pinned reads = %d, empty lists = %d: absence accepted from the racing snapshot", s.podReads, s.emptyLists)
			}
			if s.jobDeletes != 1 || s.deletedOnRace {
				t.Fatalf("Job deletions = %d (on a racing snapshot: %t), want one after a coherent snapshot", s.jobDeletes, s.deletedOnRace)
			}
		})
	}
}

// A pinned Pod that stays readable but is never listed is not absent, however
// long it is polled: the cleanup runs into its budget.
func TestPinnedCleanupNeverAcceptsAPodHiddenFromTheList(t *testing.T) {
	t.Parallel()
	for _, jobGone := range []bool{false, true} {
		s := newPinnedCleanupServer()
		s.hidden, s.jobGone = true, jobGone
		err := s.cleanup(50 * time.Millisecond)
		if err == nil {
			t.Fatalf("job gone=%t: cleanup succeeded while the pinned Pod is still present", jobGone)
		}
		if s.jobDeletes != 0 || s.podDeletes != 0 {
			t.Fatalf("job gone=%t: deletions = %d/%d on an incoherent snapshot", jobGone, s.jobDeletes, s.podDeletes)
		}
		if s.lists < 2 {
			t.Fatalf("job gone=%t: lists = %d, want the snapshot polled again", jobGone, s.lists)
		}
	}
}

// Only the empty complete list is transient. A Pod other than the pinned one
// is refused at once and nothing is deleted.
func TestPinnedCleanupStillRefusesAnotherPodAtOnce(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*pinnedCleanupServer){
		"replacement besides the pinned Pod":   func(s *pinnedCleanupServer) { s.extraPodUID = "other-uid" },
		"replacement instead of the pinned":    func(s *pinnedCleanupServer) { s.extraPodUID, s.hidden = "other-uid", true },
		"pinned listed twice":                  func(s *pinnedCleanupServer) { s.extraPodUID = "pod-uid" },
		"pinned absent by name but still list": func(s *pinnedCleanupServer) { s.extraPodUID, s.podGone = "pod-uid", true },
	} {
		t.Run(name, func(t *testing.T) {
			s := newPinnedCleanupServer()
			prepare(s)
			if err := s.cleanup(10 * time.Second); !errors.Is(err, ErrWorkerControl) {
				t.Fatalf("cleanup error = %v, want ErrWorkerControl", err)
			}
			if s.podReads != 1 || s.lists != 1 || s.jobDeletes != 0 || s.podDeletes != 0 {
				t.Fatalf("reads=%d lists=%d deletions=%d/%d, want one snapshot and no mutation", s.podReads, s.lists, s.jobDeletes, s.podDeletes)
			}
		})
	}
}
