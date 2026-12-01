package capacity

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProxmoxAbsenceRequiresHTTP404(t *testing.T) {
	for _, code := range []int{301, 302, 307, 308, 403, 404, 500, 503} {
		for _, body := range []string{"", "Configuration file 'nodes/pve-node/lxc/3012.conf' does not exist"} {
			t.Run(fmt.Sprintf("%d/%s", code, body), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code); fmt.Fprint(w, body) }))
				defer server.Close()
				runtime := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}, Client: server.Client()})
				_, err := runtime.Observe(context.Background(), 3012)
				if errors.Is(err, ErrNotFound) != (code == 404) {
					t.Fatalf("Observe() = %v, status %d alone must determine absence", err, code)
				}
			})
		}
	}
}

func TestCloneTransportTextCannotProveRefusal(t *testing.T) {
	for _, text := range []string{"transport failure", "CT is locked (disk)", "CT 3010 already exists", "VMID 3010 already exists"} {
		t.Run(text, func(t *testing.T) {
			runtime := NewProxmoxRuntime(ProxmoxConfig{BaseURL: "http://example.invalid", Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}, Client: &http.Client{Transport: classificationTransport(text)}})
			_, err := runtime.Create(context.Background(), CreateRequest{VMID: 3010, TemplateVMID: 3900, Generation: "gen", TaskID: "task"})
			if !errors.Is(err, ErrUnknown) || errors.Is(err, ErrVMIDOccupied) || errors.Is(err, ErrRejected) {
				t.Fatalf("transport text classified as refusal: %v", err)
			}
		})
	}
}

type classificationTransport string

func (s classificationTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New(string(s))
}

func TestCloneClassificationRequiresDefinitiveHTTPRefusal(t *testing.T) {
	for _, code := range []int{301, 302, 307, 308, 403, 409, 500, 502, 503} {
		for _, body := range []string{"", "CT is locked (disk)", "CT 3010 already exists", "VMID 3010 already exists"} {
			t.Run(fmt.Sprintf("%d/%s", code, body), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code); fmt.Fprint(w, body) }))
				defer server.Close()
				runtime := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Range: VMIDRange{Min: 3000, Max: 3899}, Client: server.Client()})
				_, err := runtime.Create(context.Background(), CreateRequest{VMID: 3010, TemplateVMID: 3900})
				refused := code == 403 || code == 409
				occupied := refused && (body == "CT 3010 already exists" || body == "VMID 3010 already exists")
				if errors.Is(err, ErrVMIDOccupied) != occupied || errors.Is(err, ErrUnknown) == refused || (refused && !occupied && !errors.Is(err, ErrRejected)) {
					t.Fatalf("status=%d body=%q err=%v", code, body, err)
				}
			})
		}
	}
}
