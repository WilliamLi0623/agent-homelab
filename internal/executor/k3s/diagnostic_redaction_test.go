package k3s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/jsonstrict"
)

func TestKubernetesReplyDiagnosticsAreRedacted(t *testing.T) {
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
