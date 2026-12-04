package capacity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type privateDiagnosticReader struct{}

func (privateDiagnosticReader) Read([]byte) (int, error) {
	return 0, errors.New("synthetic-private-upstream-diagnostic")
}

func TestProxmoxReceiptReadErrorsAreRedacted(t *testing.T) {
	_, err := (&ProxmoxRuntime{}).readTaskReceipt(privateDiagnosticReader{})
	if err == nil || strings.Contains(err.Error(), "synthetic-private-upstream-diagnostic") {
		t.Fatalf("receipt reader returned private diagnostic: %v", err)
	}
}

func TestProxmoxObservationParseErrorsAreRedacted(t *testing.T) {
	const marker = "synthetic-private-upstream-diagnostic"
	for _, body := range []string{fmt.Sprintf(`{%q:0,%q:1}`, marker, marker), fmt.Sprintf(`{"vmid":%q}`, marker)} {
		var observation struct{ VMID int }
		err := readObservation(strings.NewReader(body), &observation, maxTaskReplyBytes)
		if !errors.Is(err, ErrUnknown) || strings.Contains(err.Error(), marker) {
			t.Fatalf("observation parser returned private diagnostic: %v", err)
		}
	}
}

func TestProxmoxRequestErrorsKeepOnlySafeCauseClassification(t *testing.T) {
	const marker = "synthetic-private-upstream-diagnostic"
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			r := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "http://example.invalid", Client: &http.Client{Transport: redactionTransport{err: fmt.Errorf("%s: %w", marker, cause)}}})
			_, err := r.request(context.Background(), http.MethodPost, "/nodes/pve-node/lxc/3010/status/start", nil)
			if !errors.Is(err, cause) || strings.Contains(err.Error(), marker) {
				t.Fatalf("request error lost safe cause or leaked diagnostic: %v", err)
			}
			for next := err; next != nil; next = errors.Unwrap(next) {
				if strings.Contains(next.Error(), marker) {
					t.Fatal("request error retained a raw diagnostic in its unwrap chain")
				}
			}
		})
	}
	malformed := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "http://[" + marker})
	if _, err := malformed.request(context.Background(), http.MethodPost, "/nodes/pve-node/lxc/3010/status/start", nil); err == nil || strings.Contains(err.Error(), marker) {
		t.Fatalf("invalid request URL returned private diagnostic: %v", err)
	}
}

type redactionTransport struct{ err error }

func (r redactionTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, r.err }

func TestProxmoxHTTPErrorFormattingKeepsDiagnosticsPrivate(t *testing.T) {
	const marker = "synthetic-private-format-probe"
	for _, tc := range []struct {
		code     int
		body     string
		cause    error
		create   error
		occupied bool
	}{
		{400, marker, ErrRejected, ErrRejected, false},
		{404, marker, ErrNotFound, ErrUnknown, false},
		{409, "CT 3010 already exists: " + marker, ErrRejected, ErrVMIDOccupied, true},
	} {
		t.Run(http.StatusText(tc.code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.code)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			runtime := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}, Client: server.Client()})
			_, requestErr := runtime.request(context.Background(), http.MethodGet, "/nodes/pve-node/lxc/3010/config", nil)
			var status *proxmoxHTTPError
			if !errors.Is(requestErr, tc.cause) || !errors.As(requestErr, &status) || status.code != tc.code || isVMIDOccupiedError(requestErr, 3010) != tc.occupied {
				t.Fatalf("HTTP classification changed: %v", requestErr)
			}
			_, createErr := runtime.Create(context.Background(), CreateRequest{VMID: 3010, TemplateVMID: 3900})
			if !errors.Is(createErr, tc.create) {
				t.Fatalf("public Create classification changed: %v", createErr)
			}
			for _, err := range []error{requestErr, createErr} {
				for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
					if strings.Contains(fmt.Sprintf(format, err), marker) {
						t.Errorf("format %s exposed a private response body", format)
					}
				}
			}
		})
	}
}
