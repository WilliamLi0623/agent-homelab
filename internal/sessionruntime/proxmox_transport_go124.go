//go:build go1.24

package sessionruntime

import "net/http"

// Explicit Protocols overrides ForceAttemptHTTP2 on newer Go versions.
func mutationHTTP1Only(transport *http.Transport) {
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
}
