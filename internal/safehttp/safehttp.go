// Package safehttp holds HTTP client policy shared by the services that send
// credentials to fixed endpoints.
package safehttp

import "net/http"

// NoRedirect returns a copy of client (a zero client when nil) that never
// follows a redirect: the 3xx response is returned as it is, so the caller sees
// a failure and no credential or body is sent to a second location. The
// original client, its transport and its other settings are left unchanged.
func NoRedirect(client *http.Client) *http.Client {
	var refusing http.Client
	if client != nil {
		refusing = *client
	}
	refusing.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &refusing
}
