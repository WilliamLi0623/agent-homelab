package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

func TestLifecycleRequiresCompletePodLists(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"drain", "cleanup", "original-cleanup"} {
		for _, body := range []string{"", "null", `{}`, `{"items":[]}`, `{"kind":"PodList","apiVersion":"v1","items":null}`, `{"kind":"PodList","apiVersion":"v1","items":[],"ITEMS":[]}`, `{"kind":"PodList","apiVersion":"v1","items":[]} {}`, `{"kind":"PodList","apiVersion":"v1","items":[null]}`, `{"kind":"PodList","apiVersion":"v1","metadata":{"continue":"remaining-owned-pods"},"items":[]}`, `{"kind":"PodList","apiVersion":"v1","metadata":{"continue":" "},"items":[]}`, `{"kind":"PodList","apiVersion":"v1","metadata":{"continue":12},"items":[]}`, `{"kind":"PodList","apiVersion":"v1","items":[]}`} {
			t.Run(method+"/"+body, func(t *testing.T) {
				r := ambiguousRuntime(func(req *http.Request) (*http.Response, error) {
					if req.Method == http.MethodPatch {
						return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
					}
					if strings.Contains(req.URL.Path, "/jobs/") {
						return notFoundFor(req), nil
					}
					if req.Method != http.MethodGet {
						t.Fatalf("unproven list permitted %s", req.Method)
					}
					return ambiguousReply(200, body), nil
				})
				var err error
				if method == "drain" {
					err = r.Drain(context.Background(), "node")
				} else if method == "original-cleanup" {
					err = r.CleanupOriginalExecution(context.Background(), "task", "attempt", nil, jobName("task", "attempt"), "original-job-uid")
				} else {
					err = r.CleanupExecution(context.Background(), "task", "attempt")
				}
				if body == `{"kind":"PodList","apiVersion":"v1","items":[]}` {
					if err != nil {
						t.Fatalf("valid empty list=%v", err)
					}
				} else if err == nil {
					t.Fatal("unproven list completed lifecycle")
				}
			})
		}
	}
}

// All consumers must reject a foreign or incomplete envelope before using its
// items, including an empty page after a UID-bound deletion.
func podListEvidenceCases() []struct {
	name, envelope string
	valid          bool
} {
	return []struct {
		name, envelope string
		valid          bool
	}{
		{"complete", `"kind":"PodList","apiVersion":"v1"`, true},
		{"explicit-complete", `"kind":"PodList","apiVersion":"v1","metadata":{"continue":"","remainingItemCount":0}`, true},
		{"foreign-kind", `"kind":"NodeList","apiVersion":"v1"`, false},
		{"foreign-version", `"kind":"PodList","apiVersion":"batch/v1"`, false},
		{"missing-kind", `"apiVersion":"v1"`, false},
		{"missing-version", `"kind":"PodList"`, false},
		{"remaining", `"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":1}`, false},
		{"negative-remaining", `"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":-1}`, false},
		{"string-remaining", `"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":"0"}`, false},
		{"fraction-remaining", `"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":0.5}`, false},
		{"overflow-remaining", `"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":9223372036854775808}`, false},
		{"null-remaining", `"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":null}`, false},
		{"boolean-remaining", `"kind":"PodList","apiVersion":"v1","metadata":{"remainingItemCount":false}`, false},
		{"continue", `"kind":"PodList","apiVersion":"v1","metadata":{"continue":"more"}`, false},
		{"null-continue", `"kind":"PodList","apiVersion":"v1","metadata":{"continue":null}`, false},
		{"number-continue", `"kind":"PodList","apiVersion":"v1","metadata":{"continue":12}`, false},
		{"null-metadata", `"kind":"PodList","apiVersion":"v1","metadata":null`, false},
		{"array-metadata", `"kind":"PodList","apiVersion":"v1","metadata":[]`, false},
	}
}

func TestPodListEvidenceBeforeAndAfterDeletion(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"drain", "cleanup", "original-cleanup"} {
		for _, afterDelete := range []bool{false, true} {
			for _, tc := range podListEvidenceCases() {
				t.Run(fmt.Sprintf("%s/after-delete=%t/%s", method, afterDelete, tc.name), func(t *testing.T) {
					id := jobName("task", "attempt")
					jobPath := "/apis/batch/v1/namespaces/codex/jobs/" + id
					listPath := "/api/v1/namespaces/codex/pods"
					if method == "drain" {
						listPath = "/api/v1/pods"
					}
					pod := fmt.Sprintf(`{"metadata":{"namespace":"codex","name":"work","uid":"pod-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"},"ownerReferences":[{"kind":"Job","name":%q,"uid":"job-uid"}]},"spec":{"nodeName":"node"},"status":{"phase":"Running"}}`, id)
					var calls []string
					lists, jobReads := 0, 0
					r := ambiguousRuntime(func(req *http.Request) (*http.Response, error) {
						calls = append(calls, req.Method+" "+req.URL.Path)
						switch {
						case req.Method == http.MethodPatch && req.URL.Path == "/api/v1/nodes/node":
							return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
						case req.Method == http.MethodDelete:
							name, uid := "work", "pod-uid"
							if req.URL.Path == jobPath {
								name, uid = id, "job-uid"
							}
							var body struct{ Preconditions struct{ UID string } }
							if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Preconditions.UID != uid {
								t.Fatal("deletion lost original UID precondition", err)
							}
							return ambiguousReply(200, statusSuccess(name, uid)), nil
						case req.Method == http.MethodGet && req.URL.Path == jobPath:
							jobReads++
							if afterDelete && jobReads == 1 {
								return ambiguousReply(200, fmt.Sprintf(`{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":%q,"uid":"job-uid","labels":{"task_id":"task","attempt_id":"attempt","executor":"k3s"}}}`, id)), nil
							}
							return notFoundFor(req), nil
						case req.Method == http.MethodGet && req.URL.Path == listPath:
							lists++
							if afterDelete && lists == 1 {
								return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[`+pod+`]}`), nil
							}
							return ambiguousReply(200, `{`+tc.envelope+`,"items":[]}`), nil
						default:
							t.Fatalf("unexpected platform call: %s %s", req.Method, req.URL.Path)
							return nil, nil
						}
					})
					r.config.DrainPollInterval = time.Millisecond
					r.config.DrainTimeout = time.Second
					var err error
					var want []string
					if method == "drain" {
						err = r.Drain(context.Background(), "node")
						want = []string{"PATCH /api/v1/nodes/node", "GET " + listPath}
					} else {
						if method == "cleanup" {
							err = r.CleanupExecution(context.Background(), "task", "attempt")
						} else {
							err = r.CleanupOriginalExecution(context.Background(), "task", "attempt", nil, id, "job-uid")
						}
						want = []string{"GET " + jobPath}
						if afterDelete {
							want = append(want, "DELETE "+jobPath)
						}
						want = append(want, "GET "+jobPath, "GET "+listPath)
					}
					if afterDelete {
						want = append(want, "DELETE /api/v1/namespaces/codex/pods/work")
						if method != "drain" {
							want = append(want, "GET "+jobPath)
						}
						want = append(want, "GET "+listPath)
					}
					if (err == nil) != tc.valid || (!tc.valid && !errors.Is(err, ErrUnknown)) {
						t.Errorf("lifecycle result=%v, valid=%t", err, tc.valid)
					}
					if !reflect.DeepEqual(calls, want) {
						t.Errorf("platform calls=%v, want %v", calls, want)
					}
				})
			}
		}
	}
}

func TestCancellationPodListEvidenceCannotSettleAbsence(t *testing.T) {
	t.Parallel()
	for _, tc := range podListEvidenceCases() {
		t.Run(tc.name, func(t *testing.T) {
			c, db, m, p := stopFixture(t)
			p.gone, p.podList = true, `{`+tc.envelope+`,"items":[]}`
			var calls []string
			c.runtime.config.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.Method+" "+req.URL.Path)
				return p.roundTrip(req)
			})
			err := c.ReconcileMaintenance(context.Background(), m)
			after, readErr := db.GetCancellation(context.Background(), m.ID)
			if readErr != nil || (err == nil) != tc.valid || (after.State == "SETTLED") != tc.valid {
				t.Errorf("cancellation result=%v, state=%s, read=%v, valid=%t", err, after.State, readErr, tc.valid)
			}
			// The first Job read is the platform-terminal proof; this Job did not fail.
			want := []string{"GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /apis/batch/v1/namespaces/worker/jobs/job", "GET /api/v1/namespaces/worker/pods"}
			if tc.valid {
				want = append(want, "GET /api/v1/namespaces/worker/pods/pod")
			}
			if !reflect.DeepEqual(calls, want) || p.posts != 0 || p.deletes != 0 {
				t.Errorf("platform calls=%v, want %v; posts=%d deletes=%d", calls, want, p.posts, p.deletes)
			}
		})
	}
}

func TestWorkerSelectionRequiresCompletePodList(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"message", "result", "initial-target"} {
		for _, empty := range []bool{false, true} {
			for _, tc := range podListEvidenceCases() {
				t.Run(fmt.Sprintf("%s/empty=%t/%s", method, empty, tc.name), func(t *testing.T) {
					in := store.ExecutionInput{JobID: "job"}
					in.Spec.TaskID, in.Spec.AttemptID = "task", "attempt"
					in.Binding.SpecSHA256 = "sha256:" + strings.Repeat("a", 64)
					labels := `"task_id":"task","attempt_id":"attempt","executor":"k3s","` + controlSpecLabel + `":"` + controlDigestLabel(in.Binding.SpecSHA256) + `"`
					pod := `{"metadata":{"name":"work","namespace":"codex","uid":"pod-uid","labels":{` + labels + `},"ownerReferences":[{"kind":"Job","name":"job","uid":"job-uid"}]}}`
					if empty {
						pod = ""
					}
					var calls []string
					r := ambiguousRuntime(func(req *http.Request) (*http.Response, error) {
						calls = append(calls, req.Method+" "+req.URL.Path)
						switch req.URL.Path {
						case "/apis/batch/v1/namespaces/codex/jobs/job":
							return ambiguousReply(200, `{"kind":"Job","apiVersion":"batch/v1","metadata":{"name":"job","uid":"job-uid","labels":{`+labels+`}}}`), nil
						case "/api/v1/namespaces/codex/pods":
							return ambiguousReply(200, `{`+tc.envelope+`,"items":[`+pod+`]}`), nil
						case "/api/v1/namespaces/codex/pods/work:8080/proxy/v1/messages", "/api/v1/namespaces/codex/pods/work:8080/proxy/v1/result":
							return ambiguousReply(200, `{"thread_id":"thread","events":[],"commit_sha":"`+strings.Repeat("a", 40)+`"}`), nil
						default:
							t.Fatal("unexpected platform endpoint")
							return nil, nil
						}
					})
					var err error
					switch method {
					case "message":
						err = r.SendMessage(context.Background(), "job", "task", "attempt", "hello")
					case "result":
						_, err = r.CollectResult(context.Background(), "job", "task", "attempt")
					case "initial-target":
						var target ProtocolTarget
						target, err = r.protocolTarget(context.Background(), in, nil, true)
						if tc.valid && !empty && (target.PodName != "work" || target.PodUID != "pod-uid") {
							t.Error("valid list did not select the owned Pod")
						}
					}
					want := []string{"GET /apis/batch/v1/namespaces/codex/jobs/job", "GET /api/v1/namespaces/codex/pods"}
					if !tc.valid {
						if !errors.Is(err, ErrUnknown) || errors.Is(err, ErrRejected) {
							t.Errorf("unproven selection = %v, want UNKNOWN", err)
						}
					} else if empty {
						if !errors.Is(err, ErrWorkerNotReady) || errors.Is(err, ErrUnknown) {
							t.Errorf("complete empty list = %v, want not ready", err)
						}
					} else {
						if err != nil {
							t.Fatal(err)
						}
						if method == "message" {
							want = append(want, "POST /api/v1/namespaces/codex/pods/work:8080/proxy/v1/messages")
						} else if method == "result" {
							want = append(want, "GET /api/v1/namespaces/codex/pods/work:8080/proxy/v1/result")
						}
					}
					if !reflect.DeepEqual(calls, want) {
						t.Errorf("platform calls=%v, want %v", calls, want)
					}
				})
			}
		}
	}
}
