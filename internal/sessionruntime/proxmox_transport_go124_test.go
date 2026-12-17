//go:build go1.24

package sessionruntime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestMutationTransportOverridesExplicitHTTP2(t *testing.T) {
	t.Parallel()
	var mutationProtocol, readProtocol atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			readProtocol.Store(int32(r.ProtoMajor))
		} else {
			mutationProtocol.Store(int32(r.ProtoMajor))
		}
		fmt.Fprint(w, `{"data":null}`)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := server.Client()
	transport := client.Transport.(*http.Transport)
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.Protocols.SetHTTP2(true)
	runtime, err := NewProxmoxRuntime(ProxmoxConfig{BaseURL: server.URL, Node: "pve-node", Token: "test", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	if err := runtime.request(context.Background(), http.MethodPost, "/mutation", nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := runtime.request(context.Background(), http.MethodGet, "/read", nil, nil); err != nil {
		t.Fatal(err)
	}
	if mutationProtocol.Load() != 1 || readProtocol.Load() != 2 {
		t.Fatalf("mutation HTTP/%d read HTTP/%d", mutationProtocol.Load(), readProtocol.Load())
	}
}
