package k3s

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// drainItemRuntime builds the legacy or the production (controlled) runtime
// over a socket-free transport. The first Pod list returns items; every later
// list is empty. It records every platform call in order.
func drainItemRuntime(t *testing.T, controlled bool, items string) (*KubernetesRuntime, *[]string) {
	t.Helper()
	calls := []string{}
	lists := 0
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/api/v1/nodes/node":
			return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
		case r.Method == http.MethodDelete && r.URL.Path == "/api/v1/namespaces/default/pods/work":
			return ambiguousReply(200, statusSuccess("work", "work-uid")), nil
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/pods":
			lists++
			if lists == 1 {
				return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[`+items+`]}`), nil
			}
			return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
		default:
			t.Errorf("unexpected platform call: %s %s", r.Method, r.URL.Path)
			return ambiguousReply(500, `{}`), nil
		}
	})
	var runtime *KubernetesRuntime
	if controlled {
		cfg := controlTemplateConfig("https://example.invalid")
		cfg.HTTPClient = &http.Client{Transport: transport}
		runtime = NewProductionKubernetesRuntime(cfg)
	} else {
		runtime = ambiguousRuntime(transport)
	}
	runtime.config.DrainPollInterval = time.Millisecond
	runtime.config.DrainTimeout = time.Second
	return runtime, &calls
}

func drainItem(typeMeta, metadataExtra, phase string) string {
	return `{` + typeMeta + `"metadata":{"namespace":"default","name":"work","uid":"work-uid"` + metadataExtra + `},"spec":{"nodeName":"node"},"status":{"phase":"` + phase + `"}}`
}

const (
	daemonSetOwner = `,"ownerReferences":[{"apiVersion":"apps/v1","kind":"DaemonSet","name":"agent","uid":"ds-uid","controller":true}]`
	mirrorPod      = `,"annotations":{"kubernetes.io/config.mirror":"hash"}`
)

// R2-B1: a Pod-list item that explicitly declares another kind or API version
// is not a Pod. It must leave the drain unresolved before any Pod reference is
// built: no DELETE, no mirror/DaemonSet exemption, no completed drain.
func TestDrainRejectsExplicitlyForeignListItemType(t *testing.T) {
	t.Parallel()
	for _, mode := range []struct {
		name       string
		controlled bool
		extra      string
	}{
		{"legacy", false, ""},
		{"controlled", true, daemonSetOwner},
	} {
		for _, typeMeta := range []struct{ name, meta string }{
			{"node-v1", `"kind":"Node","apiVersion":"v1",`},
			{"pod-batch-v1", `"kind":"Pod","apiVersion":"batch/v1",`},
			{"node-untyped-version", `"kind":"Node",`},
			{"pod-kind-omitted-batch-v1", `"apiVersion":"batch/v1",`},
		} {
			for _, extra := range []string{mode.extra, mirrorPod} {
				name := mode.name + "/" + typeMeta.name + "/" + map[bool]string{true: "mirror", false: "owner"}[extra == mirrorPod]
				t.Run(name, func(t *testing.T) {
					runtime, calls := drainItemRuntime(t, mode.controlled, drainItem(typeMeta.meta, extra, "Running"))
					err := runtime.Drain(context.Background(), "node")
					want := []string{"PATCH /api/v1/nodes/node", "GET /api/v1/pods"}
					if !reflect.DeepEqual(*calls, want) {
						t.Errorf("calls=%v want=%v", *calls, want)
					}
					if !errors.Is(err, ErrUnknown) {
						t.Fatalf("foreign list item completed or refused drain without UNKNOWN: %v", err)
					}
					if strings.Contains(err.Error(), "work") {
						t.Errorf("diagnostic echoes the listed item name: %v", err)
					}
				})
			}
		}
	}
}

// Positive controls: untyped items (the normal list shape) and items typed as
// core/v1 Pods keep today's behavior in both modes.
func TestDrainAcceptsUntypedAndCoreV1PodListItems(t *testing.T) {
	t.Parallel()
	for _, typeMeta := range []struct{ name, meta string }{
		{"untyped", ``},
		{"pod-v1", `"kind":"Pod","apiVersion":"v1",`},
		{"pod-kind-only", `"kind":"Pod",`},
		{"v1-only", `"apiVersion":"v1",`},
	} {
		patchList := []string{"PATCH /api/v1/nodes/node", "GET /api/v1/pods"}
		for _, tc := range []struct {
			name       string
			controlled bool
			extra      string
			phase      string
			wantErr    error
			want       []string
		}{
			{"legacy/ordinary", false, "", "Running", nil, append(append([]string{}, patchList...), "DELETE /api/v1/namespaces/default/pods/work", "GET /api/v1/pods")},
			{"legacy/succeeded", false, "", "Succeeded", nil, patchList},
			{"legacy/mirror", false, mirrorPod, "Running", nil, patchList},
			{"legacy/daemonset", false, daemonSetOwner, "Running", nil, patchList},
			{"controlled/mirror", true, mirrorPod, "Running", nil, patchList},
			{"controlled/daemonset", true, daemonSetOwner, "Running", nil, patchList},
			{"controlled/ordinary", true, "", "Running", ErrWorkerControl, patchList},
		} {
			t.Run(typeMeta.name+"/"+tc.name, func(t *testing.T) {
				runtime, calls := drainItemRuntime(t, tc.controlled, drainItem(typeMeta.meta, tc.extra, tc.phase))
				err := runtime.Drain(context.Background(), "node")
				if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
					t.Fatalf("err=%v want=%v", err, tc.wantErr)
				}
				if !reflect.DeepEqual(*calls, tc.want) {
					t.Errorf("calls=%v want=%v", *calls, tc.want)
				}
			})
		}
	}
}
