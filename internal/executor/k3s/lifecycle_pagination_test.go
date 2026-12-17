package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestLifecycleRejectsPartialPodListBeforeAndAfterDelete(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"drain", "original-cleanup"} {
		for _, afterDelete := range []bool{false, true} {
			for _, empty := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/after-delete=%t/empty=%t", method, afterDelete, empty), func(t *testing.T) {
					job := jobName("task", "attempt")
					pod := fmt.Sprintf(`{"metadata":{"namespace":"codex","name":"work","uid":"original-pod","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":%q,"uid":"original-job"}]},"spec":{"nodeName":"node"},"status":{"phase":"Running"}}`, job)
					full := `{"kind":"PodList","apiVersion":"v1","items":[` + pod + `]}`
					partial := `{"kind":"PodList","apiVersion":"v1","metadata":{"continue":"remaining-owned-pods"},"items":[]}`
					if !empty {
						partial = `{"kind":"PodList","apiVersion":"v1","metadata":{"continue":"remaining-owned-pods"},"items":[` + pod + `]}`
					}
					jobDeletes, podDeletes, lists := 0, 0, 0
					r := ambiguousRuntime(func(req *http.Request) (*http.Response, error) {
						if req.Method == http.MethodPatch {
							return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
						}
						isJob := strings.Contains(req.URL.Path, "/jobs/")
						if req.Method == http.MethodDelete {
							name, uid := "work", "original-pod"
							if isJob {
								jobDeletes++
								name, uid = job, "original-job"
							} else {
								podDeletes++
							}
							var body struct {
								Preconditions struct{ UID string } `json:"preconditions"`
							}
							if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Preconditions.UID != uid {
								t.Fatalf("DELETE lost original UID binding: %q / %v", body.Preconditions.UID, err)
							}
							return ambiguousReply(200, statusSuccess(name, uid)), nil
						}
						if req.Method != http.MethodGet {
							t.Fatalf("unexpected method: %s", req.Method)
						}
						if isJob {
							if afterDelete && jobDeletes == 0 {
								return ambiguousReply(200, fmt.Sprintf(`{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":%q,"uid":"original-job","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}}}`, job)), nil
							}
							return notFoundFor(req), nil
						}
						lists++
						if afterDelete && lists == 1 {
							return ambiguousReply(200, full), nil
						}
						return ambiguousReply(200, partial), nil
					})
					r.config.DrainTimeout = 50 * time.Millisecond
					r.config.DrainPollInterval = time.Millisecond
					var err error
					if method == "drain" {
						err = r.Drain(context.Background(), "node")
					} else {
						err = r.CleanupOriginalExecution(context.Background(), "task", "attempt", nil, job, "original-job")
					}
					if !errors.Is(err, ErrUnknown) {
						t.Errorf("partial Pod list did not fail closed with UNKNOWN: %v", err)
					}
					wantJobs, wantPods, wantLists := 0, 0, 1
					if afterDelete {
						wantPods, wantLists = 1, 2
						if method == "original-cleanup" {
							wantJobs = 1
						}
					}
					if jobDeletes != wantJobs || podDeletes != wantPods || lists != wantLists {
						t.Fatalf("partial list authorized further requests: jobs=%d pods=%d lists=%d; want %d/%d/%d", jobDeletes, podDeletes, lists, wantJobs, wantPods, wantLists)
					}
				})
			}
		}
	}
}
