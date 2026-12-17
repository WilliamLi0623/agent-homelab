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

	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
)

func TestKubernetesReplyDiagnosticsAreRedacted(t *testing.T) {
	t.Parallel()
	for _, request := range []struct {
		method string
		strict bool
	}{{http.MethodPatch, true}, {http.MethodGet, true}, {http.MethodGet, false}} {
		for _, reply := range []struct {
			name, body, marker, reason string
		}{
			{"duplicate", `{"synthetic-private-kubernetes-diagnostic":0,"synthetic-private-kubernetes-diagnostic":1}`, "synthetic-private-kubernetes-diagnostic", "is malformed"},
			{"decode", `{"count":987654321098765432109876543210987654321}`, "987654321098765432109876543210987654321", "cannot be decoded"},
		} {
			if !request.strict && reply.name == "duplicate" {
				continue // Non-strict reads do not use the duplicate-key parser.
			}
			t.Run(fmt.Sprintf("%s/strict=%t/%s", request.method, request.strict, reply.name), func(t *testing.T) {
				runtime := NewProductionKubernetesRuntime(KubernetesConfig{HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return ambiguousReply(http.StatusOK, reply.body), nil
				})}})
				var output struct{ Count int }
				err := runtime.exchange(context.Background(), request.method, "http://example.invalid/evidence", nil, &output, request.strict)
				mutation := request.method != http.MethodGet
				if err == nil || errors.Is(err, ErrUnknown) != mutation || definitiveRefusal(err) || isNotFound(err) {
					t.Fatalf("malformed response changed classification: %v", err)
				}
				want := "Kubernetes " + request.method + " reply " + reply.reason
				if mutation {
					want = ErrUnknown.Error() + ": " + want
				}
				if err.Error() != want {
					t.Error("response failure did not use the fixed public diagnostic")
				}
				var decode *json.UnmarshalTypeError
				if errors.As(err, &decode) || errors.Is(err, jsonstrict.ErrDuplicateKey) {
					t.Error("public error retains a raw parser/decode cause")
				}
				for current := err; current != nil; current = errors.Unwrap(current) {
					for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
						if strings.Contains(fmt.Sprintf(format, current), reply.marker) {
							t.Errorf("format %s exposed a private diagnostic in the error chain", format)
						}
					}
				}
			})
		}
	}
}

func TestPodDeletionDiagnosticDoesNotEchoListName(t *testing.T) {
	t.Parallel()
	const marker = "synthetic-private-pod-name"
	for _, kind := range []string{"Node", "Pod"} {
		t.Run(kind, func(t *testing.T) {
			var calls []string
			lists := 0
			r := ambiguousRuntime(func(req *http.Request) (*http.Response, error) {
				calls = append(calls, req.Method+" "+req.URL.Path)
				switch req.Method {
				case http.MethodPatch:
					return ambiguousReply(200, `{"kind":"Node","apiVersion":"v1","metadata":{"name":"node"},"spec":{"unschedulable":true}}`), nil
				case http.MethodGet:
					lists++
					if lists == 1 {
						return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"name":"`+marker+`","namespace":"codex","uid":"pod-uid"},"spec":{"nodeName":"node"},"status":{"phase":"Running"}}]}`), nil
					}
					return ambiguousReply(200, `{"kind":"PodList","apiVersion":"v1","items":[]}`), nil
				case http.MethodDelete:
					return ambiguousReply(200, `{"kind":"`+kind+`","apiVersion":"v1","metadata":{"name":"`+marker+`","namespace":"codex","uid":"pod-uid"}}`), nil
				default:
					t.Fatal("unexpected platform method")
					return nil, nil
				}
			})
			r.config.DrainPollInterval = time.Millisecond
			err := r.Drain(context.Background(), "node")
			want := []string{"PATCH /api/v1/nodes/node", "GET /api/v1/pods", "DELETE /api/v1/namespaces/codex/pods/" + marker}
			if kind == "Pod" {
				want = append(want, "GET /api/v1/pods")
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrUnknown) {
				t.Fatalf("foreign deletion reply = %v, want UNKNOWN", err)
			}
			for current := err; current != nil; current = errors.Unwrap(current) {
				for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
					if strings.Contains(fmt.Sprintf(format, current), marker) {
						t.Errorf("format %s exposed upstream Pod name", format)
					}
				}
			}
			if !reflect.DeepEqual(calls, want) {
				t.Errorf("platform calls=%v, want %v", calls, want)
			}
		})
	}
}
