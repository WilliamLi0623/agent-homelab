package main

import (
	"bytes"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/api"
	"github.com/WilliamLi0623/agent-homelab/internal/store"
)

// Synthetic Access deployment values. The team name and the audience tag are
// placeholders; the signing keys are generated at test time and never stored.
const (
	testAccessTeam     = "team" + accessTeamDomainSuffix
	testAccessIssuer   = "https://" + testAccessTeam
	testPublicOrigin   = "https://console.example.invalid"
	testOperatorEmail  = "operator@example.invalid"
	testServiceName    = "client-id.access"
	testAccessKidA     = "kid-a"
	testAccessKidB     = "kid-b"
	testStaticNowEpoch = 1_900_000_000
)

var testAccessAudience = strings.Repeat("ab", 32)

var (
	testKeysOnce sync.Once
	testKeyA     *rsa.PrivateKey
	testKeyB     *rsa.PrivateKey
)

func testSigningKeys(t *testing.T) (*rsa.PrivateKey, *rsa.PrivateKey) {
	t.Helper()
	testKeysOnce.Do(func() {
		var err error
		if testKeyA, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if testKeyB, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
	})
	return testKeyA, testKeyB
}

// accessFixture is a fake Access certificate endpoint plus a settable clock.
type accessFixture struct {
	t        *testing.T
	mu       sync.Mutex
	now      time.Time
	keys     map[string]*rsa.PublicKey
	status   int
	fetches  atomic.Int64
	server   *httptest.Server
	upstream *httptest.Server
	seen     []http.Header
	created  atomic.Int64
}

func newAccessFixture(t *testing.T) *accessFixture {
	t.Helper()
	keyA, _ := testSigningKeys(t)
	fixture := &accessFixture{t: t, now: time.Unix(testStaticNowEpoch, 0), keys: map[string]*rsa.PublicKey{testAccessKidA: &keyA.PublicKey}, status: http.StatusOK}
	fixture.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.fetches.Add(1)
		fixture.mu.Lock()
		status, keys := fixture.status, fixture.keys
		fixture.mu.Unlock()
		if r.URL.Path != "/cdn-cgi/access/certs" {
			http.NotFound(w, r)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(jwksDocument(keys))
	}))
	t.Cleanup(fixture.server.Close)
	fixture.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		fixture.seen = append(fixture.seen, r.Header.Clone())
		fixture.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			fixture.created.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"task":{"id":"t1"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"tasks":[]}`)
	}))
	t.Cleanup(fixture.upstream.Close)
	return fixture
}

func jwksDocument(keys map[string]*rsa.PublicKey) map[string]any {
	var list []map[string]string
	for kid, key := range keys {
		list = append(list, map[string]string{
			"kid": kid, "kty": "RSA", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		})
	}
	return map[string]any{"keys": list, "public_cert": map[string]string{"kid": "x", "cert": "not used"}, "public_certs": []any{}}
}

func (f *accessFixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *accessFixture) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *accessFixture) setStatus(status int) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

func (f *accessFixture) serveKeys(keys map[string]*rsa.PublicKey) {
	f.mu.Lock()
	f.keys = keys
	f.mu.Unlock()
}

func (f *accessFixture) settings(adjust func(*accessSettings)) *accessSettings {
	settings := &accessSettings{
		TeamDomain:  testAccessTeam,
		Audience:    testAccessAudience,
		certsURL:    f.server.URL + "/cdn-cgi/access/certs",
		certsClient: f.server.Client(),
		clock:       f.clock,
	}
	if adjust != nil {
		adjust(settings)
	}
	return settings
}

func (f *accessFixture) handler(adjust func(*accessSettings)) *uiHandler {
	f.t.Helper()
	parsed, err := url.Parse(f.upstream.URL)
	if err != nil {
		f.t.Fatal(err)
	}
	config := uiConfig{ControllerURL: parsed, OperatorToken: hardeningToken, ControllerServiceToken: "synthetic-service-token", PublicOrigin: testPublicOrigin, Access: f.settings(adjust), limits: defaultUILimits()}
	return newUIHandler(config).(*uiHandler)
}

func (f *accessFixture) userClaims() map[string]any {
	now := f.clock().Unix()
	return map[string]any{
		"aud": []string{testAccessAudience}, "email": testOperatorEmail, "exp": now + 300, "iat": now, "nbf": now,
		"iss": testAccessIssuer, "type": "app", "identity_nonce": "nonce", "sub": "user-1", "country": "XX",
	}
}

func (f *accessFixture) serviceClaims() map[string]any {
	now := f.clock().Unix()
	return map[string]any{"type": "app", "aud": []string{testAccessAudience}, "exp": now + 300, "iss": testAccessIssuer, "common_name": testServiceName, "iat": now, "sub": ""}
}

func segment(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func mintToken(t *testing.T, key *rsa.PrivateKey, header map[string]any, claims map[string]any) string {
	t.Helper()
	signingInput := segment(t, header) + "." + segment(t, claims)
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func rsHeader(kid string) map[string]any {
	return map[string]any{"alg": "RS256", "kid": kid, "typ": "JWT"}
}

func (f *accessFixture) userToken() string {
	keyA, _ := testSigningKeys(f.t)
	return mintToken(f.t, keyA, rsHeader(testAccessKidA), f.userClaims())
}

func accessRequest(method, target, token string, body string) *http.Request {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request := httptest.NewRequest(method, target, reader)
	if token != "" {
		request.Header.Set("Cf-Access-Jwt-Assertion", token)
	}
	if method != http.MethodGet && method != http.MethodHead {
		request.Header.Set("Origin", testPublicOrigin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("Content-Type", "application/json")
	}
	return request
}

func serve(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// --- configuration ----------------------------------------------------------

func accessEnv(overrides map[string]string) func(string) string {
	values := map[string]string{
		"TASK_UI_CONTROLLER_URL":     "http://127.0.0.1:8080",
		"TASK_UI_AUTH_TOKEN":         hardeningToken,
		"TASK_UI_ACCESS_TEAM_DOMAIN": testAccessTeam,
		"TASK_UI_ACCESS_AUD":         testAccessAudience,
		"TASK_UI_PUBLIC_ORIGIN":      testPublicOrigin,
	}
	for name, value := range overrides {
		values[name] = value
	}
	return func(name string) string { return values[name] }
}

func TestLoadUIConfigAccessMode(t *testing.T) {
	config, err := loadUIConfig(accessEnv(nil), "", "", "", "")
	if err != nil {
		t.Fatalf("valid Access configuration refused: %v", err)
	}
	if config.Access == nil || config.Access.TeamDomain != testAccessTeam || config.Access.Audience != testAccessAudience || config.PublicOrigin != testPublicOrigin {
		t.Fatalf("Access configuration = %+v origin=%q", config.Access, config.PublicOrigin)
	}
	if config.Access.AllowServiceTokens || len(config.Access.AllowedEmails) != 0 {
		t.Fatalf("defaults must refuse service tokens and set no allowlist: %+v", config.Access)
	}
	accepted := map[string]map[string]string{
		"https team domain":     {"TASK_UI_ACCESS_TEAM_DOMAIN": "https://" + testAccessTeam},
		"https with slash":      {"TASK_UI_ACCESS_TEAM_DOMAIN": "https://" + testAccessTeam + "/"},
		"allowlist":             {"TASK_UI_ACCESS_ALLOWED_EMAILS": "operator@example.invalid, second@example.invalid"},
		"service tokens opt-in": {"TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS": "1"},
	}
	for name, overrides := range accepted {
		if _, err := loadUIConfig(accessEnv(overrides), "", "", "", ""); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	off, err := loadUIConfig(accessEnv(map[string]string{"TASK_UI_ACCESS_TEAM_DOMAIN": "", "TASK_UI_ACCESS_AUD": "", "TASK_UI_PUBLIC_ORIGIN": ""}), "", "", "", "")
	if err != nil || off.Access != nil {
		t.Fatalf("bearer-only configuration = %+v, %v; want Access off", off.Access, err)
	}
	allow, _ := loadUIConfig(accessEnv(map[string]string{"TASK_UI_ACCESS_ALLOWED_EMAILS": "Operator@Example.invalid"}), "", "", "", "")
	if allow.Access == nil || len(allow.Access.AllowedEmails) != 1 || allow.Access.AllowedEmails[0] != testOperatorEmail {
		t.Fatalf("allowlist not normalised: %+v", allow.Access)
	}
}

func TestLoadUIConfigRefusesBadAccessSettings(t *testing.T) {
	cases := map[string]map[string]string{
		"team domain without AUD":          {"TASK_UI_ACCESS_AUD": ""},
		"AUD without team domain":          {"TASK_UI_ACCESS_TEAM_DOMAIN": ""},
		"http team domain":                 {"TASK_UI_ACCESS_TEAM_DOMAIN": "http://" + testAccessTeam},
		"other domain":                     {"TASK_UI_ACCESS_TEAM_DOMAIN": "team.example.invalid"},
		"suffix in path":                   {"TASK_UI_ACCESS_TEAM_DOMAIN": "evil" + ".com/" + accessTeamDomainSuffix},
		"suffix in https path":             {"TASK_UI_ACCESS_TEAM_DOMAIN": "https://evil.example.invalid/" + accessTeamDomainSuffix},
		"lookalike suffix":                 {"TASK_UI_ACCESS_TEAM_DOMAIN": "team.evil" + accessTeamDomainSuffix[1:]},
		"bare suffix":                      {"TASK_UI_ACCESS_TEAM_DOMAIN": accessTeamDomainSuffix[1:]},
		"userinfo":                         {"TASK_UI_ACCESS_TEAM_DOMAIN": "https://user@" + testAccessTeam},
		"port":                             {"TASK_UI_ACCESS_TEAM_DOMAIN": testAccessTeam + ":8443"},
		"path":                             {"TASK_UI_ACCESS_TEAM_DOMAIN": "https://" + testAccessTeam + "/cdn-cgi"},
		"query":                            {"TASK_UI_ACCESS_TEAM_DOMAIN": "https://" + testAccessTeam + "?x=1"},
		"nested subdomain":                 {"TASK_UI_ACCESS_TEAM_DOMAIN": "a." + testAccessTeam},
		"short AUD":                        {"TASK_UI_ACCESS_AUD": strings.Repeat("a", 63)},
		"non-hex AUD":                      {"TASK_UI_ACCESS_AUD": strings.Repeat("g", 64)},
		"long AUD":                         {"TASK_UI_ACCESS_AUD": strings.Repeat("a", 65)},
		"missing public origin":            {"TASK_UI_PUBLIC_ORIGIN": ""},
		"http public origin":               {"TASK_UI_PUBLIC_ORIGIN": "http://console.example.invalid"},
		"public origin with path":          {"TASK_UI_PUBLIC_ORIGIN": "https://console.example.invalid/ui"},
		"public origin with userinfo":      {"TASK_UI_PUBLIC_ORIGIN": "https://u@console.example.invalid"},
		"bad allowlist entry":              {"TASK_UI_ACCESS_ALLOWED_EMAILS": "not-an-address"},
		"service tokens with allowlist":    {"TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS": "1", "TASK_UI_ACCESS_ALLOWED_EMAILS": testOperatorEmail},
		"service tokens bad value":         {"TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS": "yes"},
		"allowlist without Access":         {"TASK_UI_ACCESS_TEAM_DOMAIN": "", "TASK_UI_ACCESS_AUD": "", "TASK_UI_ACCESS_ALLOWED_EMAILS": testOperatorEmail},
		"service tokens without Access":    {"TASK_UI_ACCESS_TEAM_DOMAIN": "", "TASK_UI_ACCESS_AUD": "", "TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS": "1"},
		"bad public origin without Access": {"TASK_UI_ACCESS_TEAM_DOMAIN": "", "TASK_UI_ACCESS_AUD": "", "TASK_UI_PUBLIC_ORIGIN": "console.example.invalid"},
	}
	for name, overrides := range cases {
		if _, err := loadUIConfig(accessEnv(overrides), "", "", "", ""); err == nil {
			t.Errorf("%s: configuration accepted, want refusal", name)
		}
	}
	_, err := loadUIConfig(accessEnv(map[string]string{"TASK_UI_ACCESS_AUD": ""}), "", "", "", "")
	if err == nil || !strings.Contains(err.Error(), "TASK_UI_ACCESS_TEAM_DOMAIN") || !strings.Contains(err.Error(), "TASK_UI_ACCESS_AUD") {
		t.Fatalf("half-configured Access error = %v, want a message naming both variables", err)
	}
}

// --- token verification -----------------------------------------------------

func TestAccessTokenAuthorizesAndIsNotForwarded(t *testing.T) {
	fixture := newAccessFixture(t)
	handler := fixture.handler(nil)
	request := accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")
	request.Header.Set("Cookie", "CF_Authorization=cookie-value; other=1")
	request.Header.Set("Cf-Access-Authenticated-User-Email", testOperatorEmail)
	if response := serve(handler, request); response.Code != http.StatusOK {
		t.Fatalf("valid Access token status = %d %q, want 200", response.Code, response.Body.String())
	}
	post := accessRequest(http.MethodPost, "/ui/api/tasks", fixture.userToken(), `{"objective":"x"}`)
	post.Header.Set("Cookie", "CF_Authorization=cookie-value")
	if response := serve(handler, post); response.Code != http.StatusCreated {
		t.Fatalf("valid Access POST status = %d %q, want 201", response.Code, response.Body.String())
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if len(fixture.seen) != 2 {
		t.Fatalf("upstream saw %d requests, want 2", len(fixture.seen))
	}
	for _, header := range fixture.seen {
		for name, values := range header {
			lower := strings.ToLower(name)
			if strings.HasPrefix(lower, "cf-") || lower == "cookie" || lower == "origin" || lower == "sec-fetch-site" {
				t.Errorf("client header %s forwarded upstream", name)
			}
			for _, value := range values {
				if strings.Contains(value, "cookie-value") || strings.Contains(value, testOperatorEmail) || strings.Count(value, ".") == 2 && len(value) > 200 {
					t.Errorf("client credential forwarded upstream in %s", name)
				}
			}
		}
		if header.Get("Authorization") != "Bearer synthetic-service-token" {
			t.Errorf("upstream Authorization = %q, want the BFF service credential", header.Get("Authorization"))
		}
	}
}

func TestAccessTokenRejections(t *testing.T) {
	fixture := newAccessFixture(t)
	keyA, keyB := testSigningKeys(t)
	now := fixture.clock().Unix()
	with := func(change func(map[string]any)) map[string]any {
		claims := fixture.userClaims()
		change(claims)
		return claims
	}
	valid := fixture.userToken()
	parts := strings.Split(valid, ".")
	publicDER, err := x509.MarshalPKIXPublicKey(&keyA.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	hsInput := segment(t, map[string]any{"alg": "HS256", "kid": testAccessKidA}) + "." + segment(t, fixture.userClaims())
	mac := hmac.New(sha256.New, publicDER)
	mac.Write([]byte(hsInput))
	hsToken := hsInput + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	noneToken := segment(t, map[string]any{"alg": "none", "kid": testAccessKidA}) + "." + segment(t, fixture.userClaims()) + "."
	tampered := parts[0] + "." + segment(t, with(func(c map[string]any) { c["email"] = "intruder@example.invalid" })) + "." + parts[2]
	oversized := mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["custom"] = strings.Repeat("x", 9000) }))

	cases := map[string]string{
		"alg none":                       noneToken,
		"alg none signed":                mintToken(t, keyA, map[string]any{"alg": "none", "kid": testAccessKidA}, fixture.userClaims()),
		"HS256 with public key secret":   hsToken,
		"RS512 header":                   mintToken(t, keyA, map[string]any{"alg": "RS512", "kid": testAccessKidA}, fixture.userClaims()),
		"unknown kid":                    mintToken(t, keyA, rsHeader("kid-unknown"), fixture.userClaims()),
		"missing kid":                    mintToken(t, keyA, map[string]any{"alg": "RS256"}, fixture.userClaims()),
		"signed by another key":          mintToken(t, keyB, rsHeader(testAccessKidA), fixture.userClaims()),
		"tampered payload":               tampered,
		"wrong issuer":                   mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["iss"] = "https://" + "other" + accessTeamDomainSuffix })),
		"wrong audience":                 mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["aud"] = []string{strings.Repeat("cd", 32)} })),
		"missing audience":               mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { delete(c, "aud") })),
		"expired beyond leeway":          mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["exp"] = now - 61 })),
		"missing exp":                    mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { delete(c, "exp") })),
		"string exp":                     mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["exp"] = fmt.Sprint(now + 300) })),
		"not yet valid":                  mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["nbf"] = now + 61 })),
		"issued in the future":           mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["iat"] = now + 61 })),
		"missing iat":                    mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { delete(c, "iat") })),
		"wrong type":                     mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["type"] = "org" })),
		"no identity":                    mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { delete(c, "email") })),
		"email and common name":          mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["common_name"] = testServiceName })),
		"service token by default":       mintToken(t, keyA, rsHeader(testAccessKidA), fixture.serviceClaims()),
		"jku header":                     mintToken(t, keyA, map[string]any{"alg": "RS256", "kid": testAccessKidA, "jku": "https://attacker.example.invalid/jwks"}, fixture.userClaims()),
		"x5u header":                     mintToken(t, keyA, map[string]any{"alg": "RS256", "kid": testAccessKidA, "x5u": "https://attacker.example.invalid/cert"}, fixture.userClaims()),
		"jwk header":                     mintToken(t, keyA, map[string]any{"alg": "RS256", "kid": testAccessKidA, "jwk": map[string]string{"kty": "RSA"}}, fixture.userClaims()),
		"crit header":                    mintToken(t, keyA, map[string]any{"alg": "RS256", "kid": testAccessKidA, "crit": []string{"exp"}}, fixture.userClaims()),
		"oversized":                      oversized,
		"two segments":                   parts[0] + "." + parts[1],
		"four segments":                  valid + ".x",
		"empty signature":                parts[0] + "." + parts[1] + ".",
		"padded segment":                 parts[0] + "=." + parts[1] + "." + parts[2],
		"standard base64 alphabet":       parts[0] + "." + parts[1] + "." + strings.NewReplacer("-", "+", "_", "/").Replace(parts[2]) + "+/",
		"header not JSON":                base64.RawURLEncoding.EncodeToString([]byte("not json")) + "." + parts[1] + "." + parts[2],
		"payload not JSON":               parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte("[1,2]")) + "." + parts[2],
		"whitespace around token":        " " + valid,
		"truncated signature":            parts[0] + "." + parts[1] + "." + parts[2][:len(parts[2])-4],
		"signature of the wrong length":  parts[0] + "." + parts[1] + "." + parts[2] + "AAAA",
		"bearer scheme in Access header": "Bearer " + valid,
	}
	bodies := map[string]bool{}
	handler := fixture.handler(nil)
	for name, token := range cases {
		response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", token, ""))
		if response.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401", name, response.Code)
		}
		bodies[response.Body.String()] = true
	}
	allowlisted := fixture.handler(func(s *accessSettings) { s.AllowedEmails = []string{"someone-else@example.invalid"} })
	if response := serve(allowlisted, accessRequest(http.MethodGet, "/ui/api/tasks", valid, "")); response.Code != http.StatusUnauthorized {
		t.Errorf("e-mail outside the allowlist: status = %d, want 401", response.Code)
	} else {
		bodies[response.Body.String()] = true
	}
	cookieOnly := accessRequest(http.MethodGet, "/ui/api/tasks", "", "")
	cookieOnly.AddCookie(&http.Cookie{Name: "CF_Authorization", Value: valid})
	if response := serve(handler, cookieOnly); response.Code != http.StatusUnauthorized {
		t.Errorf("cookie-only: status = %d, want 401", response.Code)
	} else {
		bodies[response.Body.String()] = true
	}
	twoHeaders := accessRequest(http.MethodGet, "/ui/api/tasks", valid, "")
	twoHeaders.Header.Add("Cf-Access-Jwt-Assertion", valid)
	if response := serve(handler, twoHeaders); response.Code != http.StatusUnauthorized {
		t.Errorf("two assertion headers: status = %d, want 401", response.Code)
	} else {
		bodies[response.Body.String()] = true
	}
	if len(bodies) != 1 {
		t.Errorf("401 bodies differ by failed check: %v", bodies)
	}
	for body := range bodies {
		if !strings.Contains(body, accessSessionRequiredReason) {
			t.Errorf("401 body = %q, want the fixed Access reason", body)
		}
	}
	if fixture.created.Load() != 0 || len(fixture.seen) != 0 {
		t.Fatalf("a refused request reached the upstream")
	}
	// Within the leeway is still accepted.
	lenient := mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["exp"] = now - 30; c["nbf"] = now + 30; c["iat"] = now + 30 }))
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", lenient, "")); response.Code != http.StatusOK {
		t.Errorf("token within the 60 s leeway: status = %d, want 200", response.Code)
	}
	single := mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["aud"] = testAccessAudience }))
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", single, "")); response.Code != http.StatusOK {
		t.Errorf("string audience: status = %d, want 200", response.Code)
	}
	if response := serve(allowlisted, accessRequest(http.MethodGet, "/ui/api/tasks", mintToken(t, keyA, rsHeader(testAccessKidA), with(func(c map[string]any) { c["email"] = "Someone-Else@example.invalid" })), "")); response.Code != http.StatusOK {
		t.Errorf("allowlisted e-mail (case-folded): status = %d, want 200", response.Code)
	}
}

func TestAccessServiceTokensNeedExplicitOptIn(t *testing.T) {
	fixture := newAccessFixture(t)
	keyA, _ := testSigningKeys(t)
	token := mintToken(t, keyA, rsHeader(testAccessKidA), fixture.serviceClaims())
	if response := serve(fixture.handler(nil), accessRequest(http.MethodGet, "/ui/api/tasks", token, "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("service token without opt-in = %d, want 401", response.Code)
	}
	optedIn := fixture.handler(func(s *accessSettings) { s.AllowServiceTokens = true })
	if response := serve(optedIn, accessRequest(http.MethodGet, "/ui/api/tasks", token, "")); response.Code != http.StatusOK {
		t.Fatalf("service token with opt-in = %d, want 200", response.Code)
	}
	withAllowlist := fixture.handler(func(s *accessSettings) { s.AllowServiceTokens = true; s.AllowedEmails = []string{testOperatorEmail} })
	if response := serve(withAllowlist, accessRequest(http.MethodGet, "/ui/api/tasks", token, "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("service token with an allowlist = %d, want 401", response.Code)
	}
}

// --- key set ------------------------------------------------------------------

func TestAccessKeyRotationIsRateLimited(t *testing.T) {
	fixture := newAccessFixture(t)
	keyA, keyB := testSigningKeys(t)
	handler := fixture.handler(nil)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusOK {
		t.Fatalf("first token = %d", response.Code)
	}
	if got := fixture.fetches.Load(); got != 1 {
		t.Fatalf("fetches after first token = %d, want 1", got)
	}
	for i := 0; i < 5; i++ {
		serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), ""))
	}
	if got := fixture.fetches.Load(); got != 1 {
		t.Fatalf("known kid caused fetches: %d, want 1", got)
	}
	// Cloudflare rotates: kid-b is new, kid-a remains for a while.
	fixture.serveKeys(map[string]*rsa.PublicKey{testAccessKidA: &keyA.PublicKey, testAccessKidB: &keyB.PublicKey})
	fixture.advance(accessMinRefreshInterval)
	rotated := mintToken(t, keyB, rsHeader(testAccessKidB), fixture.userClaims())
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", rotated, "")); response.Code != http.StatusOK {
		t.Fatalf("token signed with the rotated key = %d, want 200", response.Code)
	}
	if got := fixture.fetches.Load(); got != 2 {
		t.Fatalf("fetches after rotation = %d, want exactly 2", got)
	}
	// An attacker sends many invented kids at once, sequentially and in parallel.
	attack := func(i int) {
		token := mintToken(t, keyA, rsHeader(fmt.Sprintf("attacker-%d", i)), fixture.userClaims())
		if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", token, "")); response.Code != http.StatusUnauthorized {
			t.Errorf("invented kid %d accepted: %d", i, response.Code)
		}
	}
	for i := 0; i < 20; i++ {
		attack(i)
	}
	if got := fixture.fetches.Load(); got != 2 {
		t.Fatalf("invented kids within the interval caused fetches: %d, want 2", got)
	}
	fixture.advance(accessMinRefreshInterval)
	var group sync.WaitGroup
	for i := 0; i < 32; i++ {
		group.Add(1)
		go func(i int) { defer group.Done(); attack(100 + i) }(i)
	}
	group.Wait()
	if got := fixture.fetches.Load(); got != 3 {
		t.Fatalf("parallel invented kids after one interval caused %d fetches, want exactly 3", got)
	}
	// Keys removed by Cloudflare stop being accepted after the next refresh.
	fixture.serveKeys(map[string]*rsa.PublicKey{testAccessKidB: &keyB.PublicKey})
	fixture.advance(accessRefreshInterval)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("retired kid still accepted after periodic refresh: %d", response.Code)
	}
}

func TestAccessCertificatesDownAtStartFailClosedThenRecover(t *testing.T) {
	fixture := newAccessFixture(t)
	fixture.setStatus(http.StatusServiceUnavailable)
	handler := fixture.handler(nil)
	for i := 0; i < 5; i++ {
		if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusUnauthorized {
			t.Fatalf("no keys ever loaded: status = %d, want 401", response.Code)
		}
	}
	if got := fixture.fetches.Load(); got != 1 {
		t.Fatalf("fetches while the endpoint is down = %d, want 1 (rate limited)", got)
	}
	fixture.setStatus(http.StatusOK)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("recovered before the retry interval: %d", response.Code)
	}
	fixture.advance(accessMinRefreshInterval)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusOK {
		t.Fatalf("after recovery: status = %d, want 200", response.Code)
	}
}

func TestAccessCertificatesRejectRedirectsAndOversizedDocuments(t *testing.T) {
	fixture := newAccessFixture(t)
	redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fixture.server.URL+"/cdn-cgi/access/certs", http.StatusFound)
	}))
	defer redirecting.Close()
	handler := fixture.handler(func(s *accessSettings) { s.certsURL = redirecting.URL + "/cdn-cgi/access/certs" })
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("certificates behind a redirect accepted: %d", response.Code)
	}
	if fixture.fetches.Load() != 0 {
		t.Fatalf("redirect was followed")
	}
	huge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		document := jwksDocument(map[string]*rsa.PublicKey{testAccessKidA: &testKeyA.PublicKey})
		document["padding"] = strings.Repeat("x", accessMaxCertsBytes)
		_ = json.NewEncoder(w).Encode(document)
	}))
	defer huge.Close()
	handler = fixture.handler(func(s *accessSettings) { s.certsURL = huge.URL + "/cdn-cgi/access/certs" })
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("oversized certificate document accepted: %d", response.Code)
	}
	small := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		weak, err := rsa.GenerateKey(rand.Reader, 1024)
		if err != nil {
			t.Error(err)
			return
		}
		_ = json.NewEncoder(w).Encode(jwksDocument(map[string]*rsa.PublicKey{testAccessKidA: &weak.PublicKey}))
	}))
	defer small.Close()
	handler = fixture.handler(func(s *accessSettings) { s.certsURL = small.URL + "/cdn-cgi/access/certs" })
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("1024-bit key accepted: %d", response.Code)
	}
}

func TestAccessStaleKeysAreBounded(t *testing.T) {
	fixture := newAccessFixture(t)
	handler := fixture.handler(nil)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusOK {
		t.Fatalf("initial = %d", response.Code)
	}
	fixture.setStatus(http.StatusBadGateway)
	fixture.advance(accessRefreshInterval + time.Minute)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusOK {
		t.Fatalf("failed periodic refresh must keep the last good keys: %d", response.Code)
	}
	if got := fixture.fetches.Load(); got != 2 {
		t.Fatalf("periodic refresh attempts = %d, want 2", got)
	}
	fixture.advance(accessMaxKeyStaleness)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusUnauthorized {
		t.Fatalf("keys older than the staleness bound still accepted: %d", response.Code)
	}
	fixture.setStatus(http.StatusOK)
	fixture.advance(accessMinRefreshInterval)
	if response := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")); response.Code != http.StatusOK {
		t.Fatalf("after the endpoint recovered: %d", response.Code)
	}
}

// --- cross-site requests -------------------------------------------------------

func TestAccessCrossSiteMatrix(t *testing.T) {
	fixture := newAccessFixture(t)
	handler := fixture.handler(nil)
	token := fixture.userToken()
	type headers struct{ origin, site, contentType string }
	post := func(h headers) int {
		request := httptest.NewRequest(http.MethodPost, "/ui/api/tasks", strings.NewReader(`{"objective":"x"}`))
		request.Header.Set("Cf-Access-Jwt-Assertion", token)
		for name, value := range map[string]string{"Origin": h.origin, "Sec-Fetch-Site": h.site, "Content-Type": h.contentType} {
			if value != "" {
				request.Header.Set(name, value)
			}
		}
		return serve(handler, request).Code
	}
	postCases := []struct {
		name string
		h    headers
		want int
	}{
		{"same origin", headers{testPublicOrigin, "same-origin", "application/json"}, http.StatusCreated},
		{"same origin without fetch metadata", headers{testPublicOrigin, "", "application/json"}, http.StatusCreated},
		{"json with charset", headers{testPublicOrigin, "same-origin", "application/json; charset=utf-8"}, http.StatusCreated},
		{"missing origin", headers{"", "same-origin", "application/json"}, http.StatusForbidden},
		{"missing origin and metadata", headers{"", "", "application/json"}, http.StatusForbidden},
		{"other origin", headers{"https://attacker.example.invalid", "cross-site", "application/json"}, http.StatusForbidden},
		{"other origin claiming same-origin", headers{"https://attacker.example.invalid", "same-origin", "application/json"}, http.StatusForbidden},
		{"null origin", headers{"null", "", "application/json"}, http.StatusForbidden},
		{"origin with path suffix", headers{testPublicOrigin + ".attacker.example.invalid", "", "application/json"}, http.StatusForbidden},
		{"http origin", headers{"http://console.example.invalid", "", "application/json"}, http.StatusForbidden},
		{"same-site", headers{testPublicOrigin, "same-site", "application/json"}, http.StatusForbidden},
		{"cross-site", headers{testPublicOrigin, "cross-site", "application/json"}, http.StatusForbidden},
		{"none on POST", headers{testPublicOrigin, "none", "application/json"}, http.StatusForbidden},
		{"text/plain", headers{testPublicOrigin, "same-origin", "text/plain"}, http.StatusForbidden},
		{"form", headers{testPublicOrigin, "same-origin", "application/x-www-form-urlencoded"}, http.StatusForbidden},
		{"multipart", headers{testPublicOrigin, "same-origin", "multipart/form-data; boundary=x"}, http.StatusForbidden},
		{"missing content type", headers{testPublicOrigin, "same-origin", ""}, http.StatusForbidden},
		{"json lookalike", headers{testPublicOrigin, "same-origin", "application/jsonx"}, http.StatusForbidden},
	}
	for _, c := range postCases {
		if got := post(c.h); got != c.want {
			t.Errorf("POST %s: status = %d, want %d", c.name, got, c.want)
		}
	}
	get := func(origin, site string) int {
		request := httptest.NewRequest(http.MethodGet, "/ui/api/tasks/t1/events/stream", nil)
		request.Header.Set("Cf-Access-Jwt-Assertion", token)
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		if site != "" {
			request.Header.Set("Sec-Fetch-Site", site)
		}
		return serve(handler, request).Code
	}
	getCases := []struct {
		name, origin, site string
		want               int
	}{
		{"no metadata", "", "", http.StatusOK},
		{"same-origin", "", "same-origin", http.StatusOK},
		{"none", "", "none", http.StatusOK},
		{"matching origin", testPublicOrigin, "same-origin", http.StatusOK},
		{"same-site", "", "same-site", http.StatusForbidden},
		{"cross-site", "", "cross-site", http.StatusForbidden},
		{"other origin", "https://attacker.example.invalid", "", http.StatusForbidden},
	}
	for _, c := range getCases {
		if got := get(c.origin, c.site); got != c.want {
			t.Errorf("GET %s: status = %d, want %d", c.name, got, c.want)
		}
	}
	if fixture.created.Load() != 3 {
		t.Fatalf("tasks created = %d, want exactly the 3 accepted POSTs", fixture.created.Load())
	}
	for _, header := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials"} {
		request := accessRequest(http.MethodGet, "/ui/api/tasks", token, "")
		request.Header.Set("Origin", testPublicOrigin)
		if value := serve(handler, request).Header().Get(header); value != "" {
			t.Errorf("CORS header %s = %q, want none", header, value)
		}
	}
}

func TestBearerRequestsKeepWorkingAndBrowserShapedOnesAreChecked(t *testing.T) {
	fixture := newAccessFixture(t)
	for name, handler := range map[string]*uiHandler{"access on": fixture.handler(nil), "access off": func() *uiHandler {
		parsed, _ := url.Parse(fixture.upstream.URL)
		return newUIHandler(uiConfig{ControllerURL: parsed, OperatorToken: hardeningToken, limits: defaultUILimits()}).(*uiHandler)
	}()} {
		// A non-browser client: no Origin, no fetch metadata, no content type.
		cli := httptest.NewRequest(http.MethodPost, "/ui/api/tasks", strings.NewReader("{}"))
		cli.Header.Set("Authorization", "Bearer "+hardeningToken)
		if got := serve(handler, cli).Code; got != http.StatusCreated {
			t.Errorf("%s: bearer CLI POST = %d, want 201", name, got)
		}
		wrong := httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil)
		wrong.Header.Set("Authorization", "Bearer wrong-"+hardeningToken)
		if got := serve(handler, wrong).Code; got != http.StatusUnauthorized {
			t.Errorf("%s: wrong bearer = %d, want 401", name, got)
		}
		crossSite := httptest.NewRequest(http.MethodPost, "/ui/api/tasks", strings.NewReader("{}"))
		crossSite.Header.Set("Authorization", "Bearer "+hardeningToken)
		crossSite.Header.Set("Origin", "https://attacker.example.invalid")
		crossSite.Header.Set("Content-Type", "text/plain")
		if got := serve(handler, crossSite).Code; got != http.StatusForbidden {
			t.Errorf("%s: cross-site bearer POST = %d, want 403", name, got)
		}
		metadataOnly := httptest.NewRequest(http.MethodPost, "/ui/api/tasks", strings.NewReader("{}"))
		metadataOnly.Header.Set("Authorization", "Bearer "+hardeningToken)
		metadataOnly.Header.Set("Sec-Fetch-Site", "cross-site")
		metadataOnly.Header.Set("Content-Type", "application/json")
		if got := serve(handler, metadataOnly).Code; got != http.StatusForbidden {
			t.Errorf("%s: cross-site metadata bearer POST = %d, want 403", name, got)
		}
	}
	// With a configured public origin, a proxy-injected bearer from the console works.
	sameOrigin := httptest.NewRequest(http.MethodPost, "/ui/api/tasks", strings.NewReader("{}"))
	sameOrigin.Header.Set("Authorization", "Bearer "+hardeningToken)
	sameOrigin.Header.Set("Origin", testPublicOrigin)
	sameOrigin.Header.Set("Sec-Fetch-Site", "same-origin")
	sameOrigin.Header.Set("Content-Type", "application/json")
	if got := serve(fixture.handler(nil), sameOrigin).Code; got != http.StatusCreated {
		t.Errorf("same-origin bearer POST = %d, want 201", got)
	}
	if fixture.fetches.Load() != 0 {
		t.Errorf("bearer requests fetched Access certificates")
	}
}

// The audit probe shape (F1): a cross-site text/plain POST with ambient auth
// must not create a task at a real Controller, in either mode.
func TestCrossSiteTextPlainPostCreatesNoTask(t *testing.T) {
	database, err := store.Open(filepath.Join(t.TempDir(), "controller.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	controller := httptest.NewServer(api.NewServer(database))
	t.Cleanup(controller.Close)
	fixture := newAccessFixture(t)
	parsed, _ := url.Parse(controller.URL)
	accessConfig := uiConfig{ControllerURL: parsed, OperatorToken: hardeningToken, PublicOrigin: testPublicOrigin, Access: fixture.settings(nil), limits: defaultUILimits()}
	bearerConfig := uiConfig{ControllerURL: parsed, OperatorToken: hardeningToken, limits: defaultUILimits()}
	body := `{"repository":"o/r","base_ref":"main","objective":"x","idempotency_key":"k1"}`
	for name, config := range map[string]uiConfig{"access": accessConfig, "bearer": bearerConfig} {
		for _, credential := range []string{"bearer", "access"} {
			if name == "bearer" && credential == "access" {
				continue
			}
			request := httptest.NewRequest(http.MethodPost, "/ui/api/tasks", strings.NewReader(body))
			request.Header.Set("Content-Type", "text/plain")
			request.Header.Set("Origin", "https://attacker.example.invalid")
			request.Header.Set("Sec-Fetch-Site", "cross-site")
			if credential == "bearer" {
				request.Header.Set("Authorization", "Bearer "+hardeningToken)
			} else {
				request.Header.Set("Cf-Access-Jwt-Assertion", fixture.userToken())
			}
			if got := serve(newUIHandler(config), request).Code; got == http.StatusCreated || got < 400 {
				t.Errorf("%s mode, %s credential: cross-site text/plain POST status = %d, want refusal", name, credential, got)
			}
		}
	}
	listing := httptest.NewRequest(http.MethodGet, "/ui/api/tasks", nil)
	listing.Header.Set("Authorization", "Bearer "+hardeningToken)
	recorder := serve(newUIHandler(bearerConfig), listing)
	var decoded struct {
		Tasks []json.RawMessage `json:"tasks"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil || len(decoded.Tasks) != 0 {
		t.Fatalf("Controller tasks after the probe = %d (%v), want 0", len(decoded.Tasks), err)
	}
}

// --- caps, audit log ---------------------------------------------------------------

func TestAccessAuthenticationRunsBeforeTheCaps(t *testing.T) {
	fixture := newAccessFixture(t)
	handler := fixture.handler(func(*accessSettings) {})
	for i := 0; i < cap(handler.proxiedCalls); i++ {
		handler.proxiedCalls <- struct{}{}
	}
	if got := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", "garbage", "")).Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request with full caps = %d, want 401", got)
	}
	if got := serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", fixture.userToken(), "")).Code; got != http.StatusServiceUnavailable {
		t.Fatalf("authenticated request with full caps = %d, want 503", got)
	}
	if got := fixture.fetches.Load(); got != 1 {
		t.Fatalf("garbage token caused certificate fetches: %d, want only the valid token's 1", got)
	}
}

func TestAccessAuditLogNamesTheUserNotTheToken(t *testing.T) {
	fixture := newAccessFixture(t)
	handler := fixture.handler(nil)
	var buffer bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buffer)
	defer log.SetOutput(previous)
	token := fixture.userToken()
	request := accessRequest(http.MethodPost, "/ui/api/tasks/t1/cancellations", token, `{"idempotency_key":"k"}`)
	request.Header.Set("Cookie", "CF_Authorization=cookie-value")
	serve(handler, request)
	serve(handler, accessRequest(http.MethodGet, "/ui/api/tasks", token, ""))
	output := buffer.String()
	if strings.Count(output, "\n") != 1 {
		t.Fatalf("audit lines = %q, want exactly one for the one state-changing request", output)
	}
	if !strings.Contains(output, fmt.Sprintf("%q", testOperatorEmail)) || !strings.Contains(output, `"/ui/api/tasks/t1/cancellations"`) {
		t.Fatalf("audit line = %q, want the quoted e-mail and route", output)
	}
	for _, secret := range []string{token, strings.Split(token, ".")[2], "cookie-value", hardeningToken} {
		if strings.Contains(output, secret) {
			t.Fatalf("audit line leaks a credential")
		}
	}
}
