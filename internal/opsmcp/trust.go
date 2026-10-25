package opsmcp

import (
	"bytes"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ConfigError contains only fixed input categories, never a supplied value or
// an underlying filesystem/parser diagnostic. It remains ErrInvalidArguments.
type ConfigError struct{ Input string }

func (e *ConfigError) Error() string { return "invalid deployment trust input: " + e.Input }
func (e *ConfigError) Unwrap() error { return ErrInvalidArguments }

// sshTrust is deliberately private. It supplies only the existing observation
// transport; no start/cancel/collection/settlement capability is added.
type sshTrust struct {
	knownHosts, identity, login string
	knownBytes, identityBytes   []byte
}
type trustPaths struct{ workers, knownHosts, identity, login, ca, custody string }

var sshLogin = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// Literal paths avoid OpenSSH token/tilde expansion and the whitespace-separated
// UserKnownHostsFile list syntax. Do not silently normalize deployment input.
func literalTrustPath(path string) bool {
	return filepath.IsAbs(path) && path != string(filepath.Separator) && filepath.Clean(path) == path &&
		!strings.ContainsAny(path, "\\$%~\"' \t\r\n") && strings.IndexFunc(path, func(r rune) bool { return r < 32 || r == 127 }) < 0
}
func overlapsPath(a, b string) bool {
	within := func(child, parent string) bool {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return within(a, b) || within(b, a)
}

func loadTrust(c *Config, p trustPaths) error {
	bundle := &trustBundle{}
	read := func(path, input string) ([]byte, error) {
		b, pin, err := readTrustInput(path, input, false)
		if err == nil {
			bundle.inputs = append(bundle.inputs, pin)
		}
		return b, err
	}
	workers, err := read(p.workers, "worker_hosts")
	if err != nil {
		return err
	}
	known, err := read(p.knownHosts, "known_hosts")
	if err != nil {
		return err
	}
	identity, err := read(p.identity, "ssh_identity")
	if err != nil {
		return err
	}
	login, err := read(p.login, "ssh_login")
	if err != nil {
		return err
	}
	user := strings.TrimSuffix(string(login), "\n")
	if !sshLogin.MatchString(user) {
		return &ConfigError{"ssh_login"}
	}
	ca, err := read(p.ca, "pve_ca")
	if err != nil {
		return err
	}
	roots, err := parseTrustCA(ca)
	if err != nil {
		return err
	}
	_, custodyPin, err := readTrustInput(p.custody, "custody_root", true)
	if err != nil {
		return err
	}
	bundle.inputs = append(bundle.inputs, custodyPin)
	custodyInfo := custodyPin.info
	for _, path := range []string{c.StatePath, c.AuditPath} {
		parent := filepath.Dir(path)
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || overlapsPath(p.custody, parent) {
			return &ConfigError{"custody_root"}
		}
		// Check ancestry without opening or creating journal/audit files.
		d, err := openTrustDirectory(parent)
		if err != nil {
			return &ConfigError{"custody_root"}
		}
		info, err := d.Stat()
		d.Close()
		if err != nil || os.SameFile(custodyInfo, info) {
			return &ConfigError{"custody_root"}
		}
	}
	hosts, err := parseWorkerHosts(workers, c)
	if err != nil {
		return err
	}
	expected := map[string]string{}
	for _, h := range hosts {
		expected[h.Host] = h.HostKey
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(string(known), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || seen[fields[0]] {
			return &ConfigError{"known_hosts"}
		}
		fingerprint, ok := publicFingerprint(fields[1] + " " + fields[2])
		if !ok || expected[fields[0]] == "" || expected[fields[0]] != fingerprint {
			return &ConfigError{"known_hosts"}
		}
		seen[fields[0]] = true
	}
	if len(seen) != len(expected) {
		return &ConfigError{"known_hosts"}
	}
	if err := bundle.validate(); err != nil {
		return err
	}
	c.WorkerHosts = hosts
	c.PVERootCAs = roots
	c.CustodyRoot = p.custody
	c.trust = bundle
	c.sshTrust = sshTrust{knownHosts: p.knownHosts, identity: p.identity, login: user, knownBytes: known, identityBytes: identity}
	return nil
}

func parseTrustCA(ca []byte) (*x509.CertPool, error) {
	roots := x509.NewCertPool()
	count := 0
	for len(bytes.TrimSpace(ca)) > 0 {
		ca = bytes.TrimSpace(ca)
		if !bytes.HasPrefix(ca, []byte("-----BEGIN CERTIFICATE-----")) {
			return nil, &ConfigError{"pve_ca"}
		}
		// pem.Decode searches past malformed input. Isolate precisely the first
		// block and reject a nested BEGIN so it cannot skip to a later valid CA.
		endMarker := []byte("-----END CERTIFICATE-----")
		end := bytes.Index(ca, endMarker)
		if end < 0 {
			return nil, &ConfigError{"pve_ca"}
		}
		end += len(endMarker)
		first := ca[:end]
		if bytes.Count(first, []byte("-----BEGIN")) != 1 {
			return nil, &ConfigError{"pve_ca"}
		}
		block, rest := pem.Decode(first)
		if block == nil || len(rest) != 0 || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, &ConfigError{"pve_ca"}
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA || !cert.BasicConstraintsValid || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
			return nil, &ConfigError{"pve_ca"}
		}
		roots.AddCert(cert)
		count++
		ca = ca[end:]
	}
	if count == 0 {
		return nil, &ConfigError{"pve_ca"}
	}
	return roots, nil
}

func parseWorkerHosts(data []byte, c *Config) (map[int]WorkerHost, error) {
	fail := func() (map[int]WorkerHost, error) { return nil, &ConfigError{"worker_hosts"} }
	var rows []map[string]json.RawMessage
	if json.Unmarshal(data, &rows) != nil || uniqueJSON(bytes.NewReader(data)) != nil || len(rows) == 0 || len(rows) > DynamicVMIDMax-DynamicVMIDMin+1 {
		return fail()
	}
	result := map[int]WorkerHost{}
	seen := map[string]bool{}
	for _, row := range rows {
		var id int
		var host, key string
		if len(row) != 3 || json.Unmarshal(row["vmid"], &id) != nil || json.Unmarshal(row["host"], &host) != nil || json.Unmarshal(row["public_key"], &key) != nil {
			return fail()
		}
		fp, ok := publicFingerprint(key)
		h := WorkerHost{Host: host, HostKey: fp}
		normalized := hostIdentity(host)
		if !ok || validateVMID(id) != nil || !validWorkerHost(h) || !contains(c.SSHHosts, host) || hostIdentity(host) == hostIdentity(c.VM101Host) || seen[normalized] || result[id].Host != "" {
			return fail()
		}
		seen[normalized] = true
		result[id] = h
	}
	return result, nil
}

// Parse the canonical public-key wire format using existing standard-library
// crypto. Certificates, options and comments are not enrollment key material.
// Supported plain keys: Ed25519, RSA >=2048 bits, ECDSA NIST P-256/384/521.
func publicFingerprint(text string) (string, bool) {
	parts := strings.Split(text, " ")
	if len(parts) != 2 {
		return "", false
	}
	wire, err := base64.StdEncoding.Strict().DecodeString(parts[1])
	if err != nil || len(wire) > 16384 || base64.StdEncoding.EncodeToString(wire) != parts[1] {
		return "", false
	}
	rest := wire
	field := func() []byte {
		if len(rest) < 4 {
			rest = nil
			return nil
		}
		n := binary.BigEndian.Uint32(rest)
		rest = rest[4:]
		if uint64(n) > uint64(len(rest)) {
			rest = nil
			return nil
		}
		v := rest[:int(n)]
		rest = rest[int(n):]
		return v
	}
	if string(field()) != parts[0] {
		return "", false
	}
	switch parts[0] {
	case "ssh-ed25519":
		if len(field()) != 32 {
			return "", false
		}
	case "ssh-rsa":
		e, n := field(), field()
		positive := func(b []byte) bool { return len(b) > 0 && b[0]&128 == 0 && (b[0] != 0 || len(b) > 1 && b[1]&128 != 0) }
		if !positive(e) || !positive(n) || len(e) > 4 {
			return "", false
		}
		exponent := new(big.Int).SetBytes(e).Int64()
		modulus := new(big.Int).SetBytes(n)
		if exponent < 3 || exponent%2 == 0 || modulus.BitLen() < 2048 || modulus.Bit(0) != 1 {
			return "", false
		}
	case "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521":
		name := string(field())
		var curve elliptic.Curve
		switch name {
		case "nistp256":
			curve = elliptic.P256()
		case "nistp384":
			curve = elliptic.P384()
		case "nistp521":
			curve = elliptic.P521()
		default:
			return "", false
		}
		if parts[0] != "ecdsa-sha2-"+name {
			return "", false
		}
		if x, _ := elliptic.Unmarshal(curve, field()); x == nil {
			return "", false
		}
	default:
		return "", false
	}
	if len(rest) != 0 {
		return "", false
	}
	sum := sha256.Sum256(wire)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:]), true
}
