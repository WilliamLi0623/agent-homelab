// Package workercontrol binds Controller-to-worker HTTP credentials to one
// immutable task, attempt, execution specification and master-key identity.
// Workers receive only a verifier; only the Controller holds a Signer.
package workercontrol

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strings"
)

const (
	HeaderAuthorization = "X-Homelab-Worker-Authorization"
	HeaderTaskID        = "X-Homelab-Task-ID"
	HeaderAttemptID     = "X-Homelab-Attempt-ID"
	HeaderSpecSHA256    = "X-Homelab-Spec-SHA256"
	HeaderKeyID         = "X-Homelab-Auth-Key-ID"

	tokenDomain = "homelab/worker-control/token/v1\x00"
	keyBytes    = 32
	tokenBytes  = 43 // Unpadded base64url of a SHA-256 MAC.
)

// Errors intentionally carry no path, identity, key, credential or wrapped
// operating-system diagnostics. They can be compared with errors.Is.
var (
	ErrIdentity     = errors.New("worker control: invalid identity")
	ErrKey          = errors.New("worker control: invalid key")
	ErrUnauthorized = errors.New("worker control: unauthorized")
	ErrRequest      = errors.New("worker control: invalid request")
)

// Identity is the non-secret, immutable binding shared by Controller and worker.
type Identity struct {
	TaskID     string
	AttemptID  string
	SpecSHA256 string
	KeyID      string
}

// Validate requires bounded ASCII identifiers and a canonical lowercase digest.
func (id Identity) Validate() error {
	if !validID(id.TaskID) || !validID(id.AttemptID) || !validID(id.KeyID) || !validDigest(id.SpecSHA256) {
		return ErrIdentity
	}
	return nil
}

func validID(value string) bool {
	if len(value) < 1 || len(value) > 128 || !asciiAlnum(value[0]) {
		return false
	}
	for i := 1; i < len(value); i++ {
		if c := value[i]; !asciiAlnum(c) && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func asciiAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func validDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for i := range value {
		if c := value[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Signer holds a private, immutable copy of the Controller master. Its ordinary
// formatting and JSON representations are redacted, including value copies.
// It is safe for concurrent use. Tokens and signed requests must never be logged.
type Signer struct {
	keyID string
	// Capture the private key in a closure, not a reflectable struct field.
	// fmt skips methods on unexported enclosing fields, and even follows
	// pointers when formatting invalid verbs. A function exposes no captured
	// environment through ordinary formatting or JSON.
	newMAC func() hash.Hash
}

func (Signer) String() string   { return "workercontrol.Signer(redacted)" }
func (Signer) GoString() string { return "workercontrol.Signer(redacted)" }
func (Signer) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "workercontrol.Signer(redacted)")
}
func (Signer) MarshalJSON() ([]byte, error) {
	return []byte(`"workercontrol.Signer(redacted)"`), nil
}

// NewSigner copies an explicitly trusted, cryptographically random 32-byte key.
// The caller supplies the entropy; no syntactic check can establish randomness.
// Production should use LoadSigner with the deployment's required owner UID (0).
// There is no ambient environment or alternate key fallback.
func NewSigner(keyID string, key []byte) (*Signer, error) {
	if !validID(keyID) || len(key) != keyBytes {
		return nil, ErrKey
	}
	var privateKey [keyBytes]byte
	copy(privateKey[:], key)
	return &Signer{keyID: keyID, newMAC: func() hash.Hash {
		return hmac.New(sha256.New, privateKey[:])
	}}, nil
}

// Token derives the base64url bearer credential for exactly id. The canonical
// input is the domain followed by key, task, attempt and spec fields, each with
// an unsigned, big-endian 32-bit byte-length prefix. The key is never returned.
func (s *Signer) Token(id Identity) (string, error) {
	if s == nil || s.newMAC == nil || s.keyID == "" {
		return "", ErrKey
	}
	if id.Validate() != nil || id.KeyID != s.keyID {
		return "", ErrIdentity
	}
	mac := s.newMAC()
	_, _ = io.WriteString(mac, tokenDomain)
	var size [4]byte
	for _, field := range []string{id.KeyID, id.TaskID, id.AttemptID, id.SpecSHA256} {
		binary.BigEndian.PutUint32(size[:], uint32(len(field)))
		_, _ = mac.Write(size[:])
		_, _ = io.WriteString(mac, field)
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

// Verifier returns the lowercase SHA-256 digest of the encoded token. This is
// the only derived credential installed on the worker; it cannot authorize a
// request. Persist the key ID and verifier binding across Controller restarts.
func (s *Signer) Verifier(id Identity) (string, error) {
	token, err := s.Token(id)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:]), nil
}

var workerHeaders = [...]string{HeaderAuthorization, HeaderTaskID, HeaderAttemptID, HeaderSpecSHA256, HeaderKeyID}

// AuthorizeRequest replaces every existing worker header, including differently
// cased map keys. Kubernetes' outer Authorization and the URL are untouched.
// Callers must verify the destination's durable platform identity before using
// this method, and must not follow redirects or log request headers.
// Upgrade/tunnel requests are refused before any credential is attached.
func (s *Signer) AuthorizeRequest(r *http.Request, id Identity) error {
	if r == nil || r.URL == nil || upgraded(r) {
		return ErrRequest
	}
	token, err := s.Token(id)
	if err != nil {
		return err
	}
	if r.Header == nil {
		r.Header = make(http.Header)
	}
	for name := range r.Header {
		for _, header := range workerHeaders {
			if strings.EqualFold(name, header) {
				delete(r.Header, name)
				break
			}
		}
	}
	r.Header.Set(HeaderAuthorization, "Bearer "+token)
	r.Header.Set(HeaderTaskID, id.TaskID)
	r.Header.Set(HeaderAttemptID, id.AttemptID)
	r.Header.Set(HeaderSpecSHA256, id.SpecSHA256)
	r.Header.Set(HeaderKeyID, id.KeyID)
	return nil
}

// Guard is the immutable worker-side binding. It contains neither a master nor
// a usable bearer token and is safe for concurrent use by all worker routes.
type Guard struct {
	identity Identity
	verifier [sha256.Size]byte
}

func NewGuard(id Identity, verifier string) (*Guard, error) {
	if id.Validate() != nil {
		return nil, ErrIdentity
	}
	if !validDigest(verifier) {
		return nil, ErrKey
	}
	digest, err := hex.DecodeString(verifier)
	if err != nil {
		return nil, ErrKey
	}
	g := &Guard{identity: id}
	copy(g.verifier[:], digest)
	return g, nil
}

// Authorize checks headers only. Invoke it before reading a body, workspace,
// model state or artifacts. Every failure returns the same public error.
// Authorization is deliberately ignored: it belongs to the Kubernetes hop.
func (g *Guard) Authorize(r *http.Request) error {
	if g == nil || g.identity.KeyID == "" || r == nil || upgraded(r) {
		return ErrUnauthorized
	}
	for _, field := range []struct{ name, want string }{
		{HeaderTaskID, g.identity.TaskID},
		{HeaderAttemptID, g.identity.AttemptID},
		{HeaderSpecSHA256, g.identity.SpecSHA256},
		{HeaderKeyID, g.identity.KeyID},
	} {
		value, ok := singleHeader(r.Header, field.name, len(field.want))
		if !ok || value != field.want {
			return ErrUnauthorized
		}
	}
	value, ok := singleHeader(r.Header, HeaderAuthorization, len("Bearer ")+tokenBytes)
	if !ok || !strings.HasPrefix(value, "Bearer ") {
		return ErrUnauthorized
	}
	token := strings.TrimPrefix(value, "Bearer ")
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(decoded) != sha256.Size || base64.RawURLEncoding.EncodeToString(decoded) != token {
		return ErrUnauthorized
	}
	digest := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(g.verifier[:], digest[:]) != 1 {
		return ErrUnauthorized
	}
	return nil
}

// Header.Get hides duplicates and manually constructed non-canonical keys.
// Count keys as well as values so that even a second empty slice is rejected.
func singleHeader(headers http.Header, name string, length int) (string, bool) {
	seen := false
	value := ""
	for key, values := range headers {
		if !strings.EqualFold(key, name) {
			continue
		}
		if seen || len(values) != 1 || len(values[0]) != length {
			return "", false
		}
		seen = true
		value = values[0]
	}
	return value, seen
}

func upgraded(r *http.Request) bool {
	if strings.EqualFold(r.Method, http.MethodConnect) {
		return true
	}
	for name, values := range r.Header {
		if strings.EqualFold(name, "Upgrade") {
			return true
		}
		if strings.EqualFold(name, "Connection") {
			for _, value := range values {
				for _, option := range strings.Split(value, ",") {
					if strings.EqualFold(strings.TrimSpace(option), "upgrade") {
						return true
					}
				}
			}
		}
	}
	return false
}
