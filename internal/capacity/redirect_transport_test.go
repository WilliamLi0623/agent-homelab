package capacity

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestProxmoxMutationTransportRefusesRedirects(t *testing.T) {
	for _, code := range []int{301, 302, 307, 308} {
		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			t.Run(http.StatusText(code)+"/"+method, func(t *testing.T) {
				var submitted, redirected atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/redirected" {
						redirected.Add(1)
						w.WriteHeader(403)
						return
					}
					submitted.Add(1)
					w.Header().Set("Location", "/redirected")
					w.WriteHeader(code)
				}))
				defer server.Close()
				client := server.Client()
				original := client.CheckRedirect
				rt := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Client: client, Range: VMIDRange{Min: 3000, Max: 3899}})
				_, err := rt.request(context.Background(), method, "/nodes/pve-node/lxc/3010", nil)
				if err == nil || errors.Is(err, ErrRejected) || submitted.Load() != 1 || redirected.Load() != 0 {
					t.Fatalf("redirect settled/replayed mutation: submitted=%d redirected=%d error=%v", submitted.Load(), redirected.Load(), err)
				}
				if original == nil && client.CheckRedirect != nil {
					t.Fatal("constructor changed caller client")
				}
			})
		}
	}
}
