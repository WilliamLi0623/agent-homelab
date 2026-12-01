package capacity

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// receiptServer answers a guest mutation with body, then serves the task
// status when asked for it.
func receiptServer(t *testing.T, mutationBody, taskStatus string) (*ProxmoxRuntime, *int) {
	t.Helper()
	mutations := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(r.URL.Path, "/tasks/"):
			_, _ = io.WriteString(w, taskStatus)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status/current"):
			_, _ = io.WriteString(w, `{"data":{"vmid":3010,"name":"codex-3010","status":"running"}}`)
		default:
			mutations++
			_, _ = io.WriteString(w, mutationBody)
		}
	}))
	t.Cleanup(server.Close)
	return NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "secret", Range: VMIDRange{Min: 3000, Max: 3899}, Client: server.Client()}), &mutations
}

func TestProxmoxMutationWithoutAReceiptIsUnknown(t *testing.T) {
	bodies := map[string]string{"empty": "", "null_data": `{"data":null}`, "invalid": "broken", "empty_task": `{"data":""}`, "object_task": `{"data":{}}`}
	actions := map[string]func(*ProxmoxRuntime) error{
		"start":   func(r *ProxmoxRuntime) error { return r.Start(context.Background(), 3010) },
		"stop":    func(r *ProxmoxRuntime) error { return r.Stop(context.Background(), 3010) },
		"destroy": func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) },
	}
	for action, call := range actions {
		for name, body := range bodies {
			t.Run(action+"/"+name, func(t *testing.T) {
				runtime, mutations := receiptServer(t, body, `{"data":{"status":"stopped","exitstatus":"OK"}}`)
				if err := call(runtime); !errors.Is(err, ErrUnknown) {
					t.Fatalf("%s with reply %q = %v after %d submissions, want ErrUnknown", action, body, err, *mutations)
				}
			})
		}
	}
}

func TestProxmoxMutationIsCompleteOnlyWhenItsTaskExitedOK(t *testing.T) {
	cases := map[string]struct {
		status  string
		unknown bool
	}{
		"task_ok":     {`{"data":{"status":"stopped","exitstatus":"OK"}}`, false},
		"task_failed": {`{"data":{"status":"stopped","exitstatus":"command failed"}}`, true},
	}
	receipts := map[string]string{"start": upidStart3010, "stop": upidStop3010, "destroy": upidDestroy3010}
	for action, call := range map[string]func(*ProxmoxRuntime) error{
		"start":   func(r *ProxmoxRuntime) error { return r.Start(context.Background(), 3010) },
		"stop":    func(r *ProxmoxRuntime) error { return r.Stop(context.Background(), 3010) },
		"destroy": func(r *ProxmoxRuntime) error { return r.Destroy(context.Background(), 3010) },
	} {
		for name, tc := range cases {
			t.Run(action+"/"+name, func(t *testing.T) {
				runtime, _ := receiptServer(t, `{"data":"`+receipts[action]+`"}`, tc.status)
				err := call(runtime)
				if tc.unknown != errors.Is(err, ErrUnknown) || (!tc.unknown && err != nil) {
					t.Fatalf("%s with task %s = %v, want unknown=%t", action, name, err, tc.unknown)
				}
			})
		}
	}
}
