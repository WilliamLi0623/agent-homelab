package capacity

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestInventoryRequiresEveryGuestIdentityBeforeClaimingAbsence(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		available  bool
		valid      bool
	}{
		{"missing", `{"data":[{}]}`, false, false},
		{"null_guest", `{"data":[null]}`, false, false},
		{"zero", `{"data":[{"vmid":0}]}`, false, false},
		{"negative", `{"data":[{"vmid":-1}]}`, false, false},
		{"null_identity", `{"data":[{"vmid":null}]}`, false, false},
		{"duplicate_identity", `{"data":[{"vmid":3010,"VMID":3011}]}`, false, false},
		{"empty", `{"data":[]}`, true, true},
		{"other_guests", `{"data":[{"vmid":3900},{"vmid":4000}]}`, true, true},
		{"target_present", `{"data":[{"vmid":3010}]}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "https://example.invalid", Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: unicodeTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || !strings.Contains(req.URL.Path, "/cluster/resources") {
					t.Fatalf("unexpected request: %s %s", req.Method, req.URL.Path)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}})
			available, err := r.TargetAvailable(context.Background(), 3010)
			if tc.valid {
				if err != nil || available != tc.available {
					t.Fatalf("valid inventory: available=%t err=%v", available, err)
				}
			} else if !errors.Is(err, ErrUnknown) || available {
				t.Fatalf("unproven inventory authorized clone: available=%t err=%v", available, err)
			}
		})
	}
}
