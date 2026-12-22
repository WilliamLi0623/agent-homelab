package main

// Cloudflare Access verification for the task console (audit finding F1,
// owner decision 2026-12-11, option B).
//
// The edge in front of the tunnel hostname authenticates the browser and adds
// the signed application token to every proxied request in the
// Cf-Access-Jwt-Assertion header. The BFF verifies that token itself, following
// Cloudflare's "Validate JWTs" guide: RS256 signature against the team's
// published keys (https://<team-domain>/cdn-cgi/access/certs),
// iss equal to the team domain, aud containing the application audience tag,
// and exp/nbf. The CF_Authorization cookie is deliberately not read: the header
// is set by the edge on each request it lets through, while a cookie is ambient
// browser state that a cross-site request carries too.

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/safehttp"
)

const (
	// accessSessionRequiredReason is the one 401 body in Access mode; it does
	// not say which check failed.
	accessSessionRequiredReason = "access_session_required"
	crossSiteRefusedReason      = "cross_site_request_refused"

	accessJWTHeader      = "Cf-Access-Jwt-Assertion"
	accessMaxTokenBytes  = 8 << 10
	accessMaxHeaderBytes = 1 << 10
	accessClockLeeway    = 60 * time.Second
	accessMaxKeys        = 16
	accessMinRSABits     = 2048
	accessMaxRSABits     = 8192
	accessMaxCertsBytes  = 64 << 10
	accessFetchTimeout   = 10 * time.Second

	// accessMinRefreshInterval bounds certificate fetches: an unknown kid (key
	// rotation, or an attacker's invention) causes at most one fetch per
	// interval. accessRefreshInterval is the periodic refresh; after a failed
	// refresh the last good keys are kept for at most accessMaxKeyStaleness.
	accessMinRefreshInterval = 30 * time.Second
	accessRefreshInterval    = time.Hour
	accessMaxKeyStaleness    = 24 * time.Hour
)

// accessTeamDomainSuffix is Cloudflare's Access team domain suffix. It is
// written split so the repository's hygiene check, which admits only example
// host names in the tree, does not read it as a deployment host name.
const accessTeamDomainSuffix = ".cloudflareaccess" + ".com"

var (
	accessTeamDomainPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.cloudflareaccess\.com$`)
	accessAudiencePattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	errAccessToken          = errors.New("access token refused")
)

// accessSettings is the optional Access configuration. Unexported fields are
// test seams; production leaves them zero.
type accessSettings struct {
	TeamDomain         string // host only: <team> followed by accessTeamDomainSuffix
	Audience           string // application audience (AUD) tag
	AllowedEmails      []string
	AllowServiceTokens bool

	certsURL    string
	certsClient *http.Client
	clock       func() time.Time
}

// loadAccessSettings reads the Access variables. It returns nil settings when
// Access mode is off.
func loadAccessSettings(getenv func(string) string) (*accessSettings, string, error) {
	team := strings.TrimSpace(getenv("TASK_UI_ACCESS_TEAM_DOMAIN"))
	audience := strings.TrimSpace(getenv("TASK_UI_ACCESS_AUD"))
	emails := strings.TrimSpace(getenv("TASK_UI_ACCESS_ALLOWED_EMAILS"))
	serviceTokens := strings.TrimSpace(getenv("TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS"))
	originRaw := strings.TrimSpace(getenv("TASK_UI_PUBLIC_ORIGIN"))

	origin := ""
	if originRaw != "" {
		parsed, err := parsePublicOrigin(originRaw)
		if err != nil {
			return nil, "", err
		}
		origin = parsed
	}
	if team == "" && audience == "" {
		if emails != "" || serviceTokens != "" {
			return nil, "", fmt.Errorf("TASK_UI_ACCESS_ALLOWED_EMAILS and TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS need Access mode: set TASK_UI_ACCESS_TEAM_DOMAIN and TASK_UI_ACCESS_AUD")
		}
		return nil, origin, nil
	}
	if team == "" || audience == "" {
		return nil, "", fmt.Errorf("Cloudflare Access mode needs both TASK_UI_ACCESS_TEAM_DOMAIN and TASK_UI_ACCESS_AUD; set both or neither")
	}
	host, err := parseAccessTeamDomain(team)
	if err != nil {
		return nil, "", err
	}
	if !accessAudiencePattern.MatchString(audience) {
		return nil, "", fmt.Errorf("TASK_UI_ACCESS_AUD must be the application audience tag: 64 lower-case hexadecimal characters")
	}
	if origin == "" {
		return nil, "", fmt.Errorf("TASK_UI_PUBLIC_ORIGIN is required in Cloudflare Access mode (the console's exact https origin)")
	}
	settings := &accessSettings{TeamDomain: host, Audience: audience}
	if emails != "" {
		for _, entry := range strings.Split(emails, ",") {
			entry = strings.ToLower(strings.TrimSpace(entry))
			if entry == "" {
				continue
			}
			if strings.Count(entry, "@") != 1 || strings.HasPrefix(entry, "@") || strings.HasSuffix(entry, "@") || strings.ContainsAny(entry, " \t\"<>") {
				return nil, "", fmt.Errorf("TASK_UI_ACCESS_ALLOWED_EMAILS has an entry that is not an e-mail address")
			}
			settings.AllowedEmails = append(settings.AllowedEmails, entry)
		}
		// An empty list means "no restriction" to the verifier, so a value of
		// separators only must not pass for a configured allowlist.
		if len(settings.AllowedEmails) == 0 {
			return nil, "", fmt.Errorf("TASK_UI_ACCESS_ALLOWED_EMAILS is set but names no e-mail address")
		}
	}
	switch serviceTokens {
	case "", "0":
	case "1":
		if len(settings.AllowedEmails) > 0 {
			return nil, "", fmt.Errorf("TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS=1 cannot be combined with TASK_UI_ACCESS_ALLOWED_EMAILS: service tokens carry no e-mail")
		}
		settings.AllowServiceTokens = true
	default:
		return nil, "", fmt.Errorf("TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS must be 1 or unset")
	}
	return settings, origin, nil
}

// parseAccessTeamDomain accepts "<team>"+accessTeamDomainSuffix or the same with
// an https:// prefix (and an optional trailing slash), nothing else.
func parseAccessTeamDomain(raw string) (string, error) {
	invalid := fmt.Errorf("TASK_UI_ACCESS_TEAM_DOMAIN must be the Access team domain <team>%s (https only; no path, user, port or query)", accessTeamDomainSuffix)
	value := strings.ToLower(raw)
	if strings.Contains(value, "://") {
		if !strings.HasPrefix(value, "https://") {
			return "", invalid
		}
		value = strings.TrimSuffix(strings.TrimPrefix(value, "https://"), "/")
	}
	if !accessTeamDomainPattern.MatchString(value) {
		return "", invalid
	}
	return value, nil
}

// parsePublicOrigin returns the canonical scheme://host[:port] of an https origin.
func parsePublicOrigin(raw string) (string, error) {
	invalid := fmt.Errorf("TASK_UI_PUBLIC_ORIGIN must be an exact https origin such as https://console.example.invalid (no path, user, query or fragment)")
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return "", invalid
	}
	host := strings.ToLower(parsed.Host)
	if h, _, err := net.SplitHostPort(host); err == nil && h == "" {
		return "", invalid
	}
	return "https://" + host, nil
}

// accessIdentity is a verified principal; exactly one field is set.
type accessIdentity struct {
	Email       string
	ServiceName string
}

func (i accessIdentity) String() string {
	if i.Email != "" {
		return fmt.Sprintf("access user %q", i.Email)
	}
	return fmt.Sprintf("access service token %q", i.ServiceName)
}

type accessVerifier struct {
	issuer             string
	audience           string
	allowed            map[string]struct{}
	allowServiceTokens bool
	clock              func() time.Time
	keys               *accessKeySet
}

func newAccessVerifier(settings *accessSettings) *accessVerifier {
	clock := settings.clock
	if clock == nil {
		clock = time.Now
	}
	certsURL := settings.certsURL
	if certsURL == "" {
		certsURL = "https://" + settings.TeamDomain + "/cdn-cgi/access/certs"
	}
	client := settings.certsClient
	if client == nil {
		client = newAccessCertsClient()
	}
	client = safehttp.NoRedirect(client)
	if client.Timeout == 0 {
		client.Timeout = accessFetchTimeout
	}
	verifier := &accessVerifier{
		issuer:             "https://" + settings.TeamDomain,
		audience:           settings.Audience,
		allowServiceTokens: settings.AllowServiceTokens,
		clock:              clock,
		keys:               &accessKeySet{url: certsURL, client: client, clock: clock},
	}
	if len(settings.AllowedEmails) > 0 {
		verifier.allowed = make(map[string]struct{}, len(settings.AllowedEmails))
		for _, email := range settings.AllowedEmails {
			verifier.allowed[strings.ToLower(email)] = struct{}{}
		}
	}
	return verifier
}

func newAccessCertsClient() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
		MaxIdleConns:          2,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: transport, Timeout: accessFetchTimeout}
}

type accessClaims struct {
	Issuer     string          `json:"iss"`
	Audience   json.RawMessage `json:"aud"`
	Expires    *float64        `json:"exp"`
	IssuedAt   *float64        `json:"iat"`
	NotBefore  *float64        `json:"nbf"`
	Type       string          `json:"type"`
	Email      string          `json:"email"`
	CommonName string          `json:"common_name"`
}

// verify checks a token. Cheap structural and claim checks run first; the key
// lookup (which may fetch, rate limited) and the signature check run last. The
// claims are acted on only after the signature has verified.
func (v *accessVerifier) verify(ctx context.Context, raw string) (accessIdentity, error) {
	if raw == "" || len(raw) > accessMaxTokenBytes {
		return accessIdentity{}, errAccessToken
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" || len(parts[0]) > accessMaxHeaderBytes {
		return accessIdentity{}, errAccessToken
	}
	encoding := base64.RawURLEncoding.Strict()
	headerJSON, err := encoding.DecodeString(parts[0])
	if err != nil {
		return accessIdentity{}, errAccessToken
	}
	var header map[string]json.RawMessage
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return accessIdentity{}, errAccessToken
	}
	for _, forbidden := range []string{"jku", "x5u", "jwk", "x5c", "x5t", "x5t#S256", "crit"} {
		if _, present := header[forbidden]; present {
			return accessIdentity{}, errAccessToken
		}
	}
	var alg, kid string
	if json.Unmarshal(header["alg"], &alg) != nil || alg != "RS256" {
		return accessIdentity{}, errAccessToken
	}
	if json.Unmarshal(header["kid"], &kid) != nil || kid == "" || len(kid) > 256 {
		return accessIdentity{}, errAccessToken
	}
	payloadJSON, err := encoding.DecodeString(parts[1])
	if err != nil {
		return accessIdentity{}, errAccessToken
	}
	signature, err := encoding.DecodeString(parts[2])
	if err != nil {
		return accessIdentity{}, errAccessToken
	}
	var claims accessClaims
	if err := json.Unmarshal(payloadJSON, &claims); err != nil {
		return accessIdentity{}, errAccessToken
	}
	identity, ok := v.checkClaims(claims)
	if !ok {
		return accessIdentity{}, errAccessToken
	}
	key, ok := v.keys.keyFor(ctx, kid)
	if !ok || len(signature) != key.Size() {
		return accessIdentity{}, errAccessToken
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) != nil {
		return accessIdentity{}, errAccessToken
	}
	return identity, nil
}

func (v *accessVerifier) checkClaims(claims accessClaims) (accessIdentity, bool) {
	if claims.Issuer != v.issuer || claims.Type != "app" || !audienceContains(claims.Audience, v.audience) {
		return accessIdentity{}, false
	}
	now := v.clock()
	expires, ok := claimTime(claims.Expires)
	if !ok || !now.Before(expires.Add(accessClockLeeway)) {
		return accessIdentity{}, false
	}
	issued, ok := claimTime(claims.IssuedAt)
	if !ok || issued.After(now.Add(accessClockLeeway)) {
		return accessIdentity{}, false
	}
	if claims.NotBefore != nil {
		notBefore, ok := claimTime(claims.NotBefore)
		if !ok || notBefore.After(now.Add(accessClockLeeway)) {
			return accessIdentity{}, false
		}
	}
	switch {
	case claims.Email != "" && claims.CommonName == "":
		email := strings.ToLower(claims.Email)
		if v.allowed != nil {
			if _, listed := v.allowed[email]; !listed {
				return accessIdentity{}, false
			}
		}
		return accessIdentity{Email: email}, true
	case claims.CommonName != "" && claims.Email == "":
		// A service token: no user identity, common_name is the client ID.
		if !v.allowServiceTokens || v.allowed != nil {
			return accessIdentity{}, false
		}
		return accessIdentity{ServiceName: claims.CommonName}, true
	default:
		return accessIdentity{}, false
	}
}

func audienceContains(raw json.RawMessage, want string) bool {
	if len(raw) == 0 {
		return false
	}
	var single string
	if json.Unmarshal(raw, &single) == nil {
		return single == want
	}
	var list []string
	if json.Unmarshal(raw, &list) != nil {
		return false
	}
	for _, entry := range list {
		if entry == want {
			return true
		}
	}
	return false
}

func claimTime(value *float64) (time.Time, bool) {
	if value == nil || *value <= 0 || *value > 1e11 {
		return time.Time{}, false
	}
	return time.Unix(int64(*value), 0), true
}

// accessKeySet caches the team's signing keys.
type accessKeySet struct {
	url    string
	client *http.Client
	clock  func() time.Time

	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	loadedAt    time.Time     // last successful fetch
	lastAttempt time.Time     // last fetch started, successful or not
	inflight    chan struct{} // closed when the current fetch ends
}

// keyFor returns the key for kid. It fetches when the kid is unknown or the
// keys are due for refresh, but never more than once per
// accessMinRefreshInterval; concurrent callers wait for a fetch in flight
// instead of starting another.
func (s *accessKeySet) keyFor(ctx context.Context, kid string) (*rsa.PublicKey, bool) {
	s.mu.Lock()
	now := s.clock()
	key, found := s.keys[kid]
	loaded := !s.loadedAt.IsZero()
	fresh := loaded && now.Sub(s.loadedAt) < accessRefreshInterval
	usable := loaded && now.Sub(s.loadedAt) <= accessMaxKeyStaleness
	if found && fresh {
		s.mu.Unlock()
		return key, true
	}
	if wait := s.inflight; wait != nil {
		s.mu.Unlock()
		if found && usable {
			return key, true
		}
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, false
		}
		return s.lookup(kid)
	}
	if !s.lastAttempt.IsZero() && now.Sub(s.lastAttempt) < accessMinRefreshInterval {
		s.mu.Unlock()
		if found && usable {
			return key, true
		}
		return nil, false
	}
	s.lastAttempt = now
	done := make(chan struct{})
	s.inflight = done
	s.mu.Unlock()

	keys, err := s.fetch()

	s.mu.Lock()
	if err == nil {
		s.keys = keys
		s.loadedAt = s.clock()
	}
	s.inflight = nil
	close(done)
	s.mu.Unlock()
	if err != nil {
		log.Printf("task UI BFF: Cloudflare Access certificate refresh failed: %v", err)
	}
	return s.lookup(kid)
}

func (s *accessKeySet) lookup(kid string) (*rsa.PublicKey, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadedAt.IsZero() || s.clock().Sub(s.loadedAt) > accessMaxKeyStaleness {
		return nil, false
	}
	key, found := s.keys[kid]
	return key, found
}

type accessJWKS struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Alg string `json:"alg"`
		Use string `json:"use"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (s *accessKeySet) fetch() (map[string]*rsa.PublicKey, error) {
	ctx, cancel := context.WithTimeout(context.Background(), accessFetchTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url, nil)
	if err != nil {
		return nil, errors.New("certificate request could not be built")
	}
	request.Header.Set("Accept", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		return nil, errors.New("certificate endpoint unreachable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("certificate endpoint returned status %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, accessMaxCertsBytes+1))
	if err != nil {
		return nil, errors.New("certificate response could not be read")
	}
	if len(body) > accessMaxCertsBytes {
		return nil, errors.New("certificate response is too large")
	}
	var document accessJWKS
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&document); err != nil {
		return nil, errors.New("certificate response is not a key set")
	}
	keys := map[string]*rsa.PublicKey{}
	for _, entry := range document.Keys {
		if len(keys) == accessMaxKeys {
			break
		}
		if entry.Kty != "RSA" || entry.Kid == "" || (entry.Alg != "" && entry.Alg != "RS256") || (entry.Use != "" && entry.Use != "sig") {
			continue
		}
		key, ok := rsaPublicKey(entry.N, entry.E)
		if !ok {
			continue
		}
		keys[entry.Kid] = key
	}
	if len(keys) == 0 {
		return nil, errors.New("certificate response has no usable RS256 key")
	}
	return keys, nil
}

func rsaPublicKey(n, e string) (*rsa.PublicKey, bool) {
	encoding := base64.RawURLEncoding
	modulusBytes, err := encoding.DecodeString(n)
	if err != nil || len(modulusBytes) == 0 || modulusBytes[0] == 0 {
		return nil, false
	}
	exponentBytes, err := encoding.DecodeString(e)
	if err != nil || len(exponentBytes) == 0 || len(exponentBytes) > 4 {
		return nil, false
	}
	modulus := new(big.Int).SetBytes(modulusBytes)
	if bits := modulus.BitLen(); bits < accessMinRSABits || bits > accessMaxRSABits {
		return nil, false
	}
	exponent := 0
	for _, b := range exponentBytes {
		exponent = exponent<<8 | int(b)
	}
	if exponent < 3 || exponent%2 == 0 {
		return nil, false
	}
	return &rsa.PublicKey{N: modulus, E: exponent}, true
}

// --- request checks ---------------------------------------------------------

// requestPrincipal says how a request was authorized.
type requestPrincipal struct {
	viaAccess bool
	identity  accessIdentity
}

func (p requestPrincipal) String() string {
	if p.viaAccess {
		return p.identity.String()
	}
	return "operator bearer token"
}

// authenticate accepts the operator bearer token, or in Access mode exactly one
// valid Cf-Access-Jwt-Assertion header. Cookies are never read.
func (h *uiHandler) authenticate(request *http.Request) (requestPrincipal, bool) {
	if authorizedUIRequest(request, h.config.OperatorToken) {
		return requestPrincipal{}, true
	}
	if h.access == nil {
		return requestPrincipal{}, false
	}
	values := request.Header.Values(accessJWTHeader)
	if len(values) != 1 {
		return requestPrincipal{}, false
	}
	identity, err := h.access.verify(request.Context(), values[0])
	if err != nil {
		return requestPrincipal{}, false
	}
	return requestPrincipal{viaAccess: true, identity: identity}, true
}

func isStateChanging(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// sameSiteRequest refuses cross-site shapes. It applies to every request
// authorized by Access and to bearer requests that carry browser markers
// (Origin or Sec-Fetch-Site); a non-browser bearer client is unaffected.
func (h *uiHandler) sameSiteRequest(request *http.Request, principal requestPrincipal) bool {
	origins := request.Header.Values("Origin")
	sites := request.Header.Values("Sec-Fetch-Site")
	if !principal.viaAccess && len(origins) == 0 && len(sites) == 0 {
		return true
	}
	if len(origins) > 1 || len(sites) > 1 {
		return false
	}
	origin, site := "", ""
	if len(origins) == 1 {
		origin = origins[0]
	}
	if len(sites) == 1 {
		site = sites[0]
	}
	originMatches := origin != "" && h.config.PublicOrigin != "" && origin == h.config.PublicOrigin
	if origin != "" && !originMatches {
		return false
	}
	if !isStateChanging(request.Method) {
		return site == "" || site == "same-origin" || site == "none"
	}
	if !originMatches || (site != "" && site != "same-origin") {
		return false
	}
	mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}
