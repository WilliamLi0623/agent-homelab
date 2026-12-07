package controllerauth

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"unicode"

	"github.com/WilliamLi0623/agent-homelab/internal/workerartifact"
)

const maxPrincipalsFileBytes = 64 << 10

var principalNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var reservedNames = map[string]bool{"anonymous": true, "default": true, "routing-state": true, "session-operator": true, "task-recovery": true}

// Like the gateway loader, reject hashes of empty and every one/two-rune
// whitespace string. Longer runs are always rejected by the header parser.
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

// LoadPrincipalsFile reads only a regular file with mode no wider than 0640.
// Errors deliberately omit paths, token/hash values and file-supplied strings.
func LoadPrincipalsFile(path string) (*Authenticator, error) {
	file, err := openPrincipalsFile(path)
	if err != nil {
		return nil, errors.New("cannot open Controller principals file")
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, errors.New("cannot stat Controller principals file")
	}
	if !info.Mode().IsRegular() || info.Mode()&^os.FileMode(0o640) != 0 {
		return nil, errors.New("Controller principals file must be regular with mode no wider than 0640")
	}
	if info.Size() > maxPrincipalsFileBytes {
		return nil, errors.New("Controller principals file exceeds 64 KiB")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxPrincipalsFileBytes+1))
	if err != nil {
		return nil, errors.New("cannot read Controller principals file")
	}
	if len(data) > maxPrincipalsFileBytes {
		return nil, errors.New("Controller principals file exceeds 64 KiB")
	}
	return parsePrincipals(data)
}

// ErrPrincipalsFileUntrusted reports that the principals file failed the
// owned-file checks (owner, mode, links, symlinks, size). It names no path.
var ErrPrincipalsFileUntrusted = errors.New("Controller principals file failed the owned-file checks")

// LoadOwnedPrincipalsFile reads the principals file to the standard of the
// Controller's private execution configuration, through the same helper
// (workerartifact.ReadOwnedFile): an absolute clean path walked with no-follow
// descriptors (no symlink in any parent or the final component), a regular
// file owned by ownerUID, mode exactly 0600, exactly one link, 1 byte to
// 64 KiB, unchanged while read. Anyone able to write this file can add a
// principal with any scope, so it gets the same protection as the execution
// configuration. Errors omit paths, token/hash values and file contents.
func LoadOwnedPrincipalsFile(path string, ownerUID uint32) (*Authenticator, error) {
	data, err := workerartifact.ReadOwnedFile(path, ownerUID, maxPrincipalsFileBytes)
	if err != nil {
		return nil, ErrPrincipalsFileUntrusted
	}
	defer clear(data)
	return parsePrincipals(data)
}

func parsePrincipals(data []byte) (*Authenticator, error) {
	invalid := errors.New("invalid Controller principals JSON or credential configuration")
	dec := json.NewDecoder(bytes.NewReader(data))
	var entries []json.RawMessage
	if dec.Decode(&entries) != nil || len(entries) == 0 {
		return nil, invalid
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, invalid
	}
	auth := &Authenticator{}
	names := map[string]bool{}
	hashes := map[[sha256.Size]byte]bool{}
	for _, entry := range entries {
		// Decode explicit keys instead of a struct so duplicate and case-folded
		// field names cannot silently replace previously supplied configuration.
		d := json.NewDecoder(bytes.NewReader(entry))
		start, err := d.Token()
		if err != nil || start != json.Delim('{') {
			return nil, invalid
		}
		seen := map[string]bool{}
		var name, hash string
		var scopes []string
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, invalid
			}
			key, ok := k.(string)
			if !ok || seen[key] {
				return nil, invalid
			}
			seen[key] = true
			var value json.RawMessage
			if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
				return nil, invalid
			}
			switch key {
			case "name":
				err = json.Unmarshal(value, &name)
			case "token_sha256":
				err = json.Unmarshal(value, &hash)
			case "scopes":
				err = json.Unmarshal(value, &scopes)
			default:
				return nil, invalid
			}
			if err != nil {
				return nil, invalid
			}
		}
		if _, err := d.Token(); err != nil {
			return nil, invalid
		}
		if len(seen) != 3 || !principalNamePattern.MatchString(name) || reservedNames[name] || names[name] {
			return nil, invalid
		}
		names[name] = true
		raw, err := hex.DecodeString(hash)
		if err != nil || len(raw) != sha256.Size {
			return nil, invalid
		}
		var digest [sha256.Size]byte
		copy(digest[:], raw)
		if _, blank := blankTokenHashes[digest]; blank || hashes[digest] {
			return nil, invalid
		}
		hashes[digest] = true
		if len(scopes) == 0 {
			return nil, invalid
		}
		allowed := map[string]struct{}{}
		for _, scope := range scopes {
			if !KnownScope(scope) {
				return nil, invalid
			}
			if _, dup := allowed[scope]; dup {
				return nil, invalid
			}
			allowed[scope] = struct{}{}
		}
		auth.credentials = append(auth.credentials, credential{digest: digest, principal: Principal{name: name, scopes: allowed}})
	}
	return auth, nil
}
