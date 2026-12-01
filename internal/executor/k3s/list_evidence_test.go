package k3s

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestLifecycleRequiresCompletePodLists(t *testing.T) {
	for _, method := range []string{"drain", "cleanup", "original-cleanup"} {
		for _, body := range []string{"", "null", `{}`, `{"items":null}`, `{"items":[],"ITEMS":[]}`, `{"items":[]} {}`, `{"items":[null]}`, `{"metadata":{"continue":"remaining-owned-pods"},"items":[]}`, `{"metadata":{"continue":" "},"items":[]}`, `{"metadata":{"continue":12},"items":[]}`, `{"items":[]}`} {
			t.Run(method+"/"+body, func(t *testing.T) {
				r := ambiguousRuntime(func(req *http.Request) (*http.Response, error) {
					if req.Method == http.MethodPatch {
						return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
					}
					if strings.Contains(req.URL.Path, "/jobs/") {
						return ambiguousReply(404, `{}`), nil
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
				if body == `{"items":[]}` {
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
