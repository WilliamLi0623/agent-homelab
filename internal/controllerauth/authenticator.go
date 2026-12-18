// Package controllerauth authenticates the Controller's ordinary HTTP routes.
// It does not authorize direct database access or special operator endpoints.
package controllerauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

// Principal is immutable after loading. No scope implies another scope.
type Principal struct {
	name   string
	scopes map[string]struct{}
}

func (p *Principal) Name() string {
	if p == nil {
		return "anonymous"
	}
	return p.name
}
func (p *Principal) Allows(scope string) bool {
	if p == nil {
		return false
	}
	_, ok := p.scopes[scope]
	return ok
}

type credential struct {
	digest    [sha256.Size]byte
	principal Principal
}

// Authenticator is immutable after loading and safe for concurrent requests.
// A zero value authorizes nobody.
type Authenticator struct {
	credentials []credential
	compare     func([]byte, []byte) int
}

// KnownScope returns whether scope is one of the eight independent grants.
func KnownScope(scope string) bool {
	switch scope {
	case "read", "read-all", "task-write", "task-cancel", "attempt-write", "turn", "dispatch", "complete":
		return true
	}
	return false
}

// Authenticate accepts exactly one Bearer header, a single space and an ASCII
// b64token of at least 32 bytes. Query strings and cookies are never consulted.
func (a *Authenticator) Authenticate(r *http.Request) *Principal {
	if a == nil {
		return nil
	}
	// Header.Values alone misses differently cased keys in an in-memory request.
	// Count case-insensitively too; real net/http requests canonicalize these keys.
	var headers []string
	for key, values := range r.Header {
		if strings.EqualFold(key, "Authorization") {
			headers = append(headers, values...)
		}
	}
	if len(headers) != 1 {
		return nil
	}
	h := headers[0]
	if len(h) < 7 || !strings.EqualFold(h[:6], "Bearer") || h[6] != ' ' {
		return nil
	}
	token := h[7:]
	if len(token) < 32 {
		return nil
	}
	padding := false
	for i := 0; i < len(token); i++ {
		c := token[i]
		if c == '=' {
			if i == 0 {
				return nil
			}
			padding = true
			continue
		}
		if padding || !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || strings.ContainsRune("._~+/-", rune(c))) {
			return nil
		}
	}
	digest := sha256.Sum256([]byte(token))
	compare := a.compare
	if compare == nil {
		compare = subtle.ConstantTimeCompare
	}
	var matched *Principal
	for i := range a.credentials {
		if compare(digest[:], a.credentials[i].digest[:]) == 1 {
			matched = &a.credentials[i].principal
		}
	}
	return matched
}

// UsesToken detects collision with a dedicated special-route token. It visits
// every digest and never reveals credential values in an error or log.
func (a *Authenticator) UsesToken(token string) bool {
	if a == nil || token == "" {
		return false
	}
	digest := sha256.Sum256([]byte(token))
	matches := 0
	for i := range a.credentials {
		matches |= subtle.ConstantTimeCompare(digest[:], a.credentials[i].digest[:])
	}
	return matches != 0
}

func (a *Authenticator) Valid() bool { return a != nil && len(a.credentials) > 0 }
