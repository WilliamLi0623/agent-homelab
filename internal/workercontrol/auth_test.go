package workercontrol

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func testIdentity() Identity {
	return Identity{TaskID: "task_one", AttemptID: "attempt_one", SpecSHA256: strings.Repeat("a", 64), KeyID: "key-v1"}
}

func testSigner(t *testing.T) (*Signer, []byte) {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	signer, err := NewSigner("key-v1", key)
	if err != nil {
		t.Fatal(err)
	}
	return signer, key
}

func signedRequest(t *testing.T, signer *Signer, identity Identity) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://example.invalid/result?revision=1", nil)
	if err := signer.AuthorizeRequest(r, identity); err != nil {
		t.Fatal(err)
	}
	return r
}

func testGuard(t *testing.T, signer *Signer, identity Identity) *Guard {
	t.Helper()
	v, err := signer.Verifier(identity)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGuard(identity, v)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestDerivationIsVersionedLengthDelimitedAndRestartStable(t *testing.T) {
	s, key := testSigner(t)
	id := testIdentity()
	token, err := s.Token(id)
	if err != nil {
		t.Fatal(err)
	}
	// Independently construct the public protocol, including all field boundaries.
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("homelab/worker-control/token/v1\x00"))
	for _, field := range []string{id.KeyID, id.TaskID, id.AttemptID, id.SpecSHA256} {
		if err := binary.Write(mac, binary.BigEndian, uint32(len(field))); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(mac, field)
	}
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if len(token) != 43 || token != want {
		t.Fatal("derivation differs from the versioned protocol")
	}
	verifier, err := s.Verifier(id)
	wantDigest := sha256.Sum256([]byte(token))
	if err != nil || verifier != hex.EncodeToString(wantDigest[:]) {
		t.Fatal("verifier is not the digest of the encoded token")
	}
	restarted, err := NewSigner(id.KeyID, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := restarted.Token(id)
	if err != nil || got != token {
		t.Fatal("same key and identity changed after restart")
	}
	key[0] ^= 0xff
	got, err = s.Token(id)
	if err != nil || got != token {
		t.Fatal("signer retained caller-owned mutable bytes")
	}
}

func TestTokensAreBoundToEveryIdentityFieldAndKey(t *testing.T) {
	s, key := testSigner(t)
	id := testIdentity()
	g := testGuard(t, s, id)
	for _, change := range []func(*Identity){
		func(v *Identity) { v.TaskID = "task_two" },
		func(v *Identity) { v.AttemptID = "attempt_two" },
		func(v *Identity) { v.SpecSHA256 = strings.Repeat("b", 64) },
	} {
		other := id
		change(&other)
		r := signedRequest(t, s, other)
		if !errors.Is(g.Authorize(r), ErrUnauthorized) {
			t.Fatal("cross-identity request accepted")
		}
		// Even if the visible headers are forged back, its token cannot cross.
		r.Header.Set(HeaderTaskID, id.TaskID)
		r.Header.Set(HeaderAttemptID, id.AttemptID)
		r.Header.Set(HeaderSpecSHA256, id.SpecSHA256)
		if !errors.Is(g.Authorize(r), ErrUnauthorized) {
			t.Fatal("cross-identity token accepted")
		}
	}
	otherID := id
	otherID.KeyID = "key-v2"
	otherSigner, err := NewSigner(otherID.KeyID, key)
	if err != nil {
		t.Fatal(err)
	}
	r := signedRequest(t, otherSigner, otherID)
	r.Header.Set(HeaderKeyID, id.KeyID)
	if !errors.Is(g.Authorize(r), ErrUnauthorized) {
		t.Fatal("cross-key-id token accepted")
	}
	if _, err := s.Token(otherID); !errors.Is(err, ErrIdentity) {
		t.Fatal("signer accepted another key id")
	}
	rotated, _ := testSigner(t)
	if !errors.Is(g.Authorize(signedRequest(t, rotated, id)), ErrUnauthorized) {
		t.Fatal("changed master with reused key id accepted")
	}
	// These pairs would collide with naive delimiter-free concatenation.
	id.TaskID, id.AttemptID = "ab", "c"
	a, _ := s.Token(id)
	id.TaskID, id.AttemptID = "a", "bc"
	b, _ := s.Token(id)
	if a == b {
		t.Fatal("field boundaries are not authenticated")
	}
}

func TestIdentityAndVerifierValidation(t *testing.T) {
	s, _ := testSigner(t)
	badIDs := []Identity{{}}
	for _, field := range []string{"task", "attempt", "key", "spec"} {
		for _, value := range []string{"", " ", "trailing ", " leading", "a,b", "a\nb", "a\tb", "a/b", "a:b", "é", "_start", strings.Repeat("a", 129)} {
			id := testIdentity()
			switch field {
			case "task":
				id.TaskID = value
			case "attempt":
				id.AttemptID = value
			case "key":
				id.KeyID = value
			case "spec":
				id.SpecSHA256 = value
			}
			badIDs = append(badIDs, id)
		}
	}
	for _, spec := range []string{strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("a", 63), strings.Repeat("a", 65)} {
		id := testIdentity()
		id.SpecSHA256 = spec
		badIDs = append(badIDs, id)
	}
	for _, id := range badIDs {
		if !errors.Is(id.Validate(), ErrIdentity) {
			t.Fatal("invalid identity accepted")
		}
		if token, err := s.Token(id); token != "" || !errors.Is(err, ErrIdentity) {
			t.Fatal("invalid identity derived a token")
		}
		if guard, err := NewGuard(id, strings.Repeat("a", 64)); guard != nil || !errors.Is(err, ErrIdentity) {
			t.Fatal("invalid guard identity accepted")
		}
	}
	for _, verifier := range []string{"", strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("a", 65), " " + strings.Repeat("a", 64)} {
		if guard, err := NewGuard(testIdentity(), verifier); guard != nil || !errors.Is(err, ErrKey) {
			t.Fatal("invalid verifier accepted")
		}
	}
	for _, n := range []int{0, 1, 31, 33, 4096} {
		if signer, err := NewSigner("key-v1", make([]byte, n)); signer != nil || !errors.Is(err, ErrKey) {
			t.Fatal("invalid key length accepted")
		}
	}
	if signer, err := NewSigner("bad key", make([]byte, 32)); signer != nil || !errors.Is(err, ErrKey) {
		t.Fatal("invalid key id accepted")
	}
	valid := testIdentity()
	valid.TaskID = strings.Repeat("a", 128)
	valid.AttemptID = "A-._09"
	if err := valid.Validate(); err != nil {
		t.Fatal("bounded valid identity rejected")
	}
}

func TestGuardRejectsAmbiguousHeadersAndAcceptsCaseInsensitiveNames(t *testing.T) {
	s, _ := testSigner(t)
	id := testIdentity()
	g := testGuard(t, s, id)
	headers := []string{HeaderAuthorization, HeaderTaskID, HeaderAttemptID, HeaderSpecSHA256, HeaderKeyID}
	for _, header := range headers {
		for _, mutation := range []string{"missing", "empty", "repeat", "case-repeat", "comma", "leading", "trailing", "newline", "huge"} {
			t.Run(header+"/"+mutation, func(t *testing.T) {
				r := signedRequest(t, s, id)
				value := r.Header.Get(header)
				switch mutation {
				case "missing":
					r.Header.Del(header)
				case "empty":
					r.Header[http.CanonicalHeaderKey(header)] = nil
				case "repeat":
					r.Header.Add(header, value)
				case "case-repeat":
					r.Header[strings.ToLower(header)] = []string{value}
				case "comma":
					r.Header.Set(header, value+","+value)
				case "leading":
					r.Header.Set(header, " "+value)
				case "trailing":
					r.Header.Set(header, value+"\t")
				case "newline":
					r.Header.Set(header, value+"\r\n")
				case "huge":
					r.Header.Set(header, strings.Repeat("a", 1<<20))
				}
				if !errors.Is(g.Authorize(r), ErrUnauthorized) {
					t.Fatal("ambiguous or malformed header accepted")
				}
			})
		}
		r := signedRequest(t, s, id)
		value := r.Header.Get(header)
		r.Header.Del(header)
		r.Header[strings.ToLower(header)] = []string{value}
		if err := g.Authorize(r); err != nil {
			t.Fatal("case-insensitive header name rejected")
		}
	}
	r := signedRequest(t, s, id)
	r.Header.Set("Authorization", r.Header.Get(HeaderAuthorization))
	r.Header.Del(HeaderAuthorization)
	if !errors.Is(g.Authorize(r), ErrUnauthorized) {
		t.Fatal("outer authorization accepted as worker credential")
	}
	for _, value := range []string{"bearer " + strings.Repeat("a", 43), "Bearer  " + strings.Repeat("a", 43), "Bearer " + strings.Repeat("a", 42), "Bearer " + strings.Repeat("a", 44), "Bearer " + strings.Repeat("a", 42) + "+"} {
		r := signedRequest(t, s, id)
		r.Header.Set(HeaderAuthorization, value)
		if !errors.Is(g.Authorize(r), ErrUnauthorized) {
			t.Fatal("malformed token accepted")
		}
	}
}

func TestAuthorizeRequestPreservesOuterAuthorizationAndURLAndReplacesWorkerHeaders(t *testing.T) {
	s, _ := testSigner(t)
	id := testIdentity()
	r := httptest.NewRequest(http.MethodPost, "http://example.invalid/messages?revision=1", nil)
	r.Header["Authorization"] = []string{"Bearer synthetic-outer"}
	r.Header["authorization"] = []string{"synthetic-preserved-lowercase"}
	beforeOuter := append([]string(nil), r.Header["Authorization"]...)
	beforeLower := append([]string(nil), r.Header["authorization"]...)
	beforeURL := r.URL.String()
	for _, h := range []string{HeaderAuthorization, HeaderTaskID, HeaderAttemptID, HeaderSpecSHA256, HeaderKeyID} {
		r.Header[h] = []string{"stale", "stale"}
		r.Header[strings.ToLower(h)] = []string{"stale"}
	}
	if err := s.AuthorizeRequest(r, id); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(beforeOuter, r.Header["Authorization"]) || !reflect.DeepEqual(beforeLower, r.Header["authorization"]) || r.URL.String() != beforeURL {
		t.Fatal("outer credentials or URL changed")
	}
	if err := testGuard(t, s, id).Authorize(r); err != nil {
		t.Fatal("authorizer left stale ambiguous headers")
	}
	for _, mutation := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Upgrade", "websocket") },
		func(r *http.Request) { r.Header["upgrade"] = []string{""} },
		func(r *http.Request) { r.Header.Set("Connection", "keep-alive, UpGrAdE") },
		func(r *http.Request) { r.Header["connection"] = []string{"Upgrade"} },
		func(r *http.Request) { r.Method = http.MethodConnect },
	} {
		r := httptest.NewRequest(http.MethodGet, "http://example.invalid/", nil)
		mutation(r)
		before := r.Header.Clone()
		if !errors.Is(s.AuthorizeRequest(r, id), ErrRequest) || !reflect.DeepEqual(before, r.Header) {
			t.Fatal("upgrade request received worker credentials or was mutated")
		}
		authed := signedRequest(t, s, id)
		mutation(authed)
		if !errors.Is(testGuard(t, s, id).Authorize(authed), ErrUnauthorized) {
			t.Fatal("guard accepted upgrade request")
		}
	}
}

type panicBody struct{}

func (panicBody) Read([]byte) (int, error) { panic("body read before authorization") }
func (panicBody) Close() error             { return nil }

func TestGuardRunsBeforeBodyAndEffects(t *testing.T) {
	s, _ := testSigner(t)
	g := testGuard(t, s, testIdentity())
	effects := 0
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.Authorize(r) != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		effects++
		_, _ = io.ReadAll(r.Body)
	})
	r := httptest.NewRequest(http.MethodPost, "http://example.invalid/messages", nil)
	r.Body = panicBody{}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || effects != 0 {
		t.Fatal("authentication did not precede body and effects")
	}
}

func TestSecretsAreRedactedFromFormattingJSONAndErrors(t *testing.T) {
	s, key := testSigner(t)
	token, _ := s.Token(testIdentity())
	for objectIndex, object := range []any{s, *s, struct{ Signer *Signer }{s}, struct{ signer Signer }{*s}} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d"} {
			output := fmt.Sprintf(format, object)
			for _, secret := range []string{token, hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key), fmt.Sprint(key)} {
				if strings.Contains(output, secret) {
					t.Fatalf("formatter disclosed secret material: object %d, verb %s", objectIndex, format)
				}
			}
		}
		encoded, err := json.Marshal(object)
		if err != nil || bytes.Contains(encoded, key) || bytes.Contains(encoded, []byte(token)) || bytes.Contains(encoded, []byte(hex.EncodeToString(key))) {
			t.Fatal("JSON disclosed secret material or failed")
		}
	}
	r := signedRequest(t, s, testIdentity())
	r.Header.Set(HeaderAuthorization, "Bearer "+token+"synthetic-secret-marker")
	err := testGuard(t, s, testIdentity()).Authorize(r)
	if err != ErrUnauthorized || err.Error() != "worker control: unauthorized" {
		t.Fatal("authorization error is not a fixed sentinel")
	}
}

func TestSignerAndGuardAreConcurrentAndNilSafe(t *testing.T) {
	s, _ := testSigner(t)
	id := testIdentity()
	g := testGuard(t, s, id)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				r := httptest.NewRequest(http.MethodGet, "http://example.invalid/health", nil)
				if err := s.AuthorizeRequest(r, id); err != nil {
					t.Error("concurrent signing failed")
					return
				}
				if err := g.Authorize(r); err != nil {
					t.Error("concurrent authorization failed")
					return
				}
			}
		}()
	}
	wg.Wait()
	var nilSigner *Signer
	var nilGuard *Guard
	if token, err := nilSigner.Token(id); token != "" || !errors.Is(err, ErrKey) {
		t.Fatal("nil signer failed open")
	}
	if !errors.Is(nilGuard.Authorize(signedRequest(t, s, id)), ErrUnauthorized) || !errors.Is(g.Authorize(nil), ErrUnauthorized) {
		t.Fatal("nil guard or request failed open")
	}
	if !errors.Is(s.AuthorizeRequest(nil, id), ErrRequest) || !errors.Is(s.AuthorizeRequest(&http.Request{}, id), ErrRequest) {
		t.Fatal("nil request or URL failed open")
	}
}
