//go:build !go1.24

package sessionruntime

import "net/http"

// Go 1.22/1.23 use ForceAttemptHTTP2 and TLSNextProto exclusively.
func mutationHTTP1Only(*http.Transport) {}
