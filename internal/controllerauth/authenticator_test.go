package controllerauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func fixture(t *testing.T, tokens ...string) *Authenticator {
	t.Helper()
	entries := make([]string, len(tokens))
	for i, token := range tokens {
		h := sha256.Sum256([]byte(token))
		entries[i] = fmt.Sprintf(`{"name":"p%d","token_sha256":"%s","scopes":["read"]}`, i, hex.EncodeToString(h[:]))
	}
	a, err := parsePrincipals([]byte("[" + strings.Join(entries, ",") + "]"))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestStrictBearerAndFullDigestComparison(t *testing.T) {
	token := strings.Repeat("a", 43)
	a := fixture(t, token, strings.Repeat("b", 43), strings.Repeat("c", 43))
	for _, tc := range []struct {
		name        string
		headers     []string
		allow       bool
		comparisons int
	}{
		{"missing", nil, false, 0}, {"valid", []string{"Bearer " + token}, true, 3}, {"case", []string{"bEaReR " + token}, true, 3},
		{"last", []string{"Bearer " + strings.Repeat("c", 43)}, true, 3}, {"unknown", []string{"Bearer " + strings.Repeat("d", 43)}, false, 3},
		{"digest is not token", []string{"Bearer " + hashOf(token)}, false, 3},
		{"duplicate", []string{"Bearer " + token, "Bearer " + token}, false, 0}, {"basic", []string{"Basic " + token}, false, 0},
		{"spaces", []string{"Bearer  " + token}, false, 0}, {"trailing", []string{"Bearer " + token + " "}, false, 0},
		{"tab", []string{"Bearer\t" + token}, false, 0}, {"embedded", []string{"Bearer " + token + " x"}, false, 0},
		{"comma", []string{"Bearer " + token + ",Bearer " + token}, false, 0}, {"short", []string{"Bearer short"}, false, 0},
		{"empty", []string{"Bearer "}, false, 0}, {"unicode", []string{"Bearer " + strings.Repeat("\u3000", 32)}, false, 0},
		{"control", []string{"Bearer " + token + "\x00"}, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			a.compare = func(x, y []byte) int {
				n++
				if len(x) != sha256.Size || len(y) != sha256.Size {
					t.Fatal("non digest comparison")
				}
				return subtle.ConstantTimeCompare(x, y)
			}
			r := httptest.NewRequest("GET", "/v1/tasks?access_token="+token, nil)
			for _, h := range tc.headers {
				r.Header.Add("Authorization", h)
			}
			r.AddCookie(&http.Cookie{Name: "access_token", Value: token})
			p := a.Authenticate(r)
			if (p != nil) != tc.allow || n != tc.comparisons {
				t.Fatalf("allowed=%v comparisons=%d", p != nil, n)
			}
			if p != nil && (!p.Allows("read") || p.Allows("dispatch")) {
				t.Fatal("scope isolation lost")
			}
		})
	}
}

func TestMixedCaseAuthorizationKeysCannotHideDuplicate(t *testing.T) {
	token := strings.Repeat("a", 43)
	a := fixture(t, token)
	r := httptest.NewRequest("GET", "/", nil)
	r.Header["Authorization"] = []string{"Bearer " + token}
	r.Header["authorization"] = []string{"Bearer " + token}
	if a.Authenticate(r) != nil {
		t.Fatal("mixed-case duplicate authorization accepted")
	}
}

func TestBearerPaddingGrammarWithMatchingDigests(t *testing.T) {
	for _, tc := range []struct {
		name, token string
		want        bool
	}{
		{"internal-padding", strings.Repeat("a", 20) + "=" + strings.Repeat("b", 22), false},
		{"padding-only", strings.Repeat("=", 43), false},
		{"trailing-padding", strings.Repeat("a", 43) + "==", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := fixture(t, tc.token)
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("Authorization", "Bearer "+tc.token)
			if (a.Authenticate(r) != nil) != tc.want {
				t.Fatalf("matching digest credential accepted=%v, want %v", !tc.want, tc.want)
			}
		})
	}
}
