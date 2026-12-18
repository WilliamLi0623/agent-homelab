package mcp

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"unicode"
)

const (
	// DefaultPrincipalName names the principal of the single shared gateway token.
	DefaultPrincipalName = "default"

	maxPrincipalsFileBytes = 64 << 10
	maxPrincipalsFileMode  = os.FileMode(0o640)
)

var principalNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// blankTokenHashes holds SHA-256 of tokens that carry no secret: the empty
// string (what `printf %s "$TOKEN" | sha256sum` yields when TOKEN is unset) and
// every whitespace-only string of one or two characters, where whitespace is
// exactly what strings.TrimSpace removes (unicode.IsSpace). That includes "\n"
// (`echo "$TOKEN" | sha256sum` with TOKEN unset) and "\r\n". Longer whitespace
// runs are not enumerated: the authenticator refuses every credential that is
// empty after trimming before it hashes anything, so such a hash can never
// authenticate; this list only catches common configuration mistakes at start.
var blankTokenHashes = func() map[[sha256.Size]byte]struct{} {
	var spaces []rune
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) {
			spaces = append(spaces, r)
		}
	}
	hashes := map[[sha256.Size]byte]struct{}{sha256.Sum256(nil): {}}
	for _, first := range spaces {
		hashes[sha256.Sum256([]byte(string(first)))] = struct{}{}
		for _, second := range spaces {
			hashes[sha256.Sum256([]byte(string([]rune{first, second})))] = struct{}{}
		}
	}
	return hashes
}()

// Principal is an authenticated gateway client. A nil allowlist permits every
// tool, which is the behavior of the single shared token.
type Principal struct {
	Name            string
	allowed         map[string]struct{}
	controllerToken string
}

// ControllerToken returns the optional upstream Controller bearer token bound to
// this principal, or empty when the gateway's default Controller token applies.
func (p *Principal) ControllerToken() string {
	if p == nil {
		return ""
	}
	return p.controllerToken
}

// DefaultPrincipal is the principal of the shared gateway token: every tool.
func DefaultPrincipal() *Principal { return &Principal{Name: DefaultPrincipalName} }

// NewPrincipal returns a principal limited to exactly the named tools.
func NewPrincipal(name string, tools []string) *Principal {
	allowed := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		allowed[tool] = struct{}{}
	}
	return &Principal{Name: name, allowed: allowed}
}

// Allows reports whether the principal may list and call the tool. A nil
// principal allows nothing.
func (p *Principal) Allows(tool string) bool {
	if p == nil {
		return false
	}
	if p.allowed == nil {
		return true
	}
	_, ok := p.allowed[tool]
	return ok
}

// PrincipalAuthenticator is implemented by authenticators that identify the
// caller. Authenticators without it are treated as the default principal.
type PrincipalAuthenticator interface {
	AuthenticatePrincipal(*http.Request) (*Principal, error)
}

// PrincipalCredential binds a principal to the SHA-256 of its bearer token.
type PrincipalCredential struct {
	Name            string
	TokenSHA256     [sha256.Size]byte
	ControllerToken string
	Principal       *Principal
}

type principalEntry struct {
	Name                *string   `json:"name"`
	TokenSHA256         *string   `json:"token_sha256"`
	Tools               *[]string `json:"tools"`
	ControllerTokenFile *string   `json:"controller_token_file"`
}

// LoadPrincipalsFile reads and validates a principals file. The file must be a
// regular file whose mode is no wider than 0640. Error text never contains
// hash or token values.
func LoadPrincipalsFile(path, defaultToken string, toolNames []string) ([]PrincipalCredential, error) {
	file, err := openPrincipalsFile(path)
	if err != nil {
		return nil, fmt.Errorf("open principals file: %w", unwrapPathError(err))
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat principals file: %w", unwrapPathError(err))
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("principals file must be a regular file")
	}
	if info.Mode()&^maxPrincipalsFileMode != 0 {
		return nil, fmt.Errorf("principals file mode %s is wider than 0640", info.Mode())
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPrincipalsFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read principals file: %w", unwrapPathError(err))
	}
	if len(data) > maxPrincipalsFileBytes {
		return nil, fmt.Errorf("principals file exceeds %d bytes", maxPrincipalsFileBytes)
	}
	return parsePrincipals(data, defaultToken, toolNames)
}

func parsePrincipals(data []byte, defaultToken string, toolNames []string) ([]PrincipalCredential, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var entries []principalEntry
	if err := decoder.Decode(&entries); err != nil {
		return nil, errors.New("principals file must be a JSON list of {name, token_sha256, tools}")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, errors.New("principals file must contain exactly one JSON list")
	}
	if len(entries) == 0 {
		return nil, errors.New("principals file lists no principals")
	}
	known := make(map[string]struct{}, len(toolNames))
	for _, name := range toolNames {
		known[name] = struct{}{}
	}
	if strings.TrimSpace(defaultToken) == "" {
		return nil, errors.New("the shared gateway token is empty")
	}
	defaultHash := sha256.Sum256([]byte(defaultToken))
	names := make(map[string]struct{}, len(entries))
	hashes := make(map[[sha256.Size]byte]struct{}, len(entries))
	credentials := make([]PrincipalCredential, 0, len(entries))
	for index, entry := range entries {
		position := index + 1
		if entry.Name == nil || !principalNamePattern.MatchString(*entry.Name) {
			return nil, fmt.Errorf("principal %d: name must match %s", position, principalNamePattern)
		}
		name := *entry.Name
		if name == DefaultPrincipalName {
			return nil, fmt.Errorf("principal %q: name is reserved for the shared gateway token", name)
		}
		if _, dup := names[name]; dup {
			return nil, fmt.Errorf("principal %q: duplicate name", name)
		}
		names[name] = struct{}{}
		if entry.TokenSHA256 == nil {
			return nil, fmt.Errorf("principal %q: token_sha256 is required", name)
		}
		raw, err := hex.DecodeString(*entry.TokenSHA256)
		if err != nil || len(raw) != sha256.Size {
			return nil, fmt.Errorf("principal %q: token_sha256 must be %d hex characters", name, 2*sha256.Size)
		}
		var hash [sha256.Size]byte
		copy(hash[:], raw)
		if _, blank := blankTokenHashes[hash]; blank {
			return nil, fmt.Errorf("principal %q: token_sha256 is the hash of an empty or whitespace-only token", name)
		}
		if subtle.ConstantTimeCompare(hash[:], defaultHash[:]) == 1 {
			return nil, fmt.Errorf("principal %q: must not reuse the shared gateway token", name)
		}
		if _, dup := hashes[hash]; dup {
			return nil, fmt.Errorf("principal %q: token_sha256 is already used by another principal", name)
		}
		hashes[hash] = struct{}{}
		if entry.Tools == nil || len(*entry.Tools) == 0 {
			return nil, fmt.Errorf("principal %q: tools must list at least one tool", name)
		}
		seen := make(map[string]struct{}, len(*entry.Tools))
		for _, tool := range *entry.Tools {
			if _, ok := known[tool]; !ok {
				return nil, fmt.Errorf("principal %q: unknown tool %q", name, tool)
			}
			if _, dup := seen[tool]; dup {
				return nil, fmt.Errorf("principal %q: duplicate tool %q", name, tool)
			}
			seen[tool] = struct{}{}
		}
		p := NewPrincipal(name, *entry.Tools)
		var controllerToken string
		if entry.ControllerTokenFile != nil {
			tokPath := strings.TrimSpace(*entry.ControllerTokenFile)
			if tokPath == "" || tokPath != *entry.ControllerTokenFile || strings.ContainsRune(tokPath, 0) {
				return nil, fmt.Errorf("principal %q: invalid controller_token_file path", name)
			}
			tok, err := loadPrincipalControllerToken(tokPath, defaultToken, hash)
			if err != nil {
				return nil, fmt.Errorf("principal %q: controller_token_file rejected: %w", name, err)
			}
			controllerToken = tok
			p.controllerToken = tok
		}
		credentials = append(credentials, PrincipalCredential{Name: name, TokenSHA256: hash, ControllerToken: controllerToken, Principal: p})
	}
	return credentials, nil
}

func loadPrincipalControllerToken(path, defaultGatewayToken string, principalHash [sha256.Size]byte) (string, error) {
	file, err := openPrincipalsFile(path)
	if err != nil {
		return "", unwrapPathError(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", unwrapPathError(err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("must be a regular file")
	}
	if info.Mode()&^maxPrincipalsFileMode != 0 {
		return "", fmt.Errorf("file mode %s is wider than 0640", info.Mode())
	}
	const maxTokenBytes = 4096
	data, err := io.ReadAll(io.LimitReader(file, maxTokenBytes+1))
	if err != nil {
		return "", unwrapPathError(err)
	}
	if len(data) > maxTokenBytes {
		return "", errors.New("token file exceeds limit")
	}
	tok := strings.TrimSpace(string(data))
	if len(tok) < 32 || !remoteBearerPattern.MatchString(tok) {
		return "", errors.New("invalid controller bearer token")
	}
	tokHash := sha256.Sum256([]byte(tok))
	if subtle.ConstantTimeCompare([]byte(tok), []byte(defaultGatewayToken)) == 1 || subtle.ConstantTimeCompare(tokHash[:], principalHash[:]) == 1 {
		return "", errors.New("controller token must differ from gateway token")
	}
	return tok, nil
}

// unwrapPathError drops the path from an *os.PathError so operators see the
// cause without the message repeating configuration values.
func unwrapPathError(err error) error {
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Err
	}
	return err
}
