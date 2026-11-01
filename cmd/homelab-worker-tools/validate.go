package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

const (
	hostPin   = "HOMELAB_RUN_AGENT_HOST"
	workerPin = "HOMELAB_RUN_AGENT_WORKER_ID"
	// The compiled worker-tier harness for this build is codex. These are
	// exactly its credential names in selectedEnvironment's codex case in
	// cmd/homelab-run-agent/runner.go (the design's lines 320-327 equivalent).
	// Either or both may be present; no other harness's keys are imported.
	credentialAllowlist = "OPENAI_API_KEY,CODEX_API_KEY"
)

func parseCredential(data []byte) (map[string]string, []string, error) {
	var names []string
	for _, name := range strings.Split(credentialAllowlist, ",") {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, name+"=") {
				names = append(names, name)
				break
			}
		}
	}
	if len(names) == 0 {
		return nil, nil, execenv.ErrEnvironment
	}
	values, err := execenv.ParseEnv(data, names)
	return values, names, err
}

func parsePins(data []byte) (map[string]string, error) {
	values, err := execenv.ParseEnv(data, []string{hostPin, workerPin})
	if err != nil {
		return nil, err
	}
	host := values[hostPin]
	valid := net.ParseIP(host) != nil
	if !valid && len(host) <= 253 {
		valid = host != ""
		for _, label := range strings.Split(host, ".") {
			if len(label) == 0 || len(label) > 63 || strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
				valid = false
			}
		}
	}
	id, err := strconv.Atoi(values[workerPin])
	if !valid || err != nil || id < 3000 || id > 3899 || strconv.Itoa(id) != values[workerPin] {
		return nil, execenv.ErrEnvironment
	}
	// As with the run-agent's deployment pins, this validates grammar and
	// range, not independently discovered platform identity. The enrollment
	// helper must compare this VMID to its observed target before submission.
	return values, nil
}

func validatePayload(name string, data []byte) bool {
	switch name {
	case "objective":
		return len(data) > 0 && len(data) <= 16<<10 && utf8.Valid(data) && !bytes.ContainsRune(data, 0)
	case "host-key":
		return validPrivateKey(data)
	case "host-key-pub":
		return validPublicKey(data)
	case "authorized-key":
		return bytes.HasPrefix(data, []byte("restrict ")) && validPublicKey(data[len("restrict "):])
	case "run-agent-pins":
		_, err := parsePins(data)
		return err == nil
	case "harness-credential":
		_, _, err := parseCredential(data)
		return err == nil
	case "workload-bundle":
		return bytes.HasPrefix(data, []byte("# v2 git bundle\n")) || bytes.HasPrefix(data, []byte("# v3 git bundle\n"))
	}
	return false
}

func validPublicKey(data []byte) bool {
	line := strings.TrimSuffix(string(data), "\n")
	parts := strings.Split(line, " ")
	if len(parts) != 2 || parts[0] != "ssh-ed25519" {
		return false
	}
	wire, err := base64.StdEncoding.Strict().DecodeString(parts[1])
	return err == nil && base64.StdEncoding.EncodeToString(wire) == parts[1] && validPublicWire(wire)
}

func wireField(rest *[]byte) ([]byte, bool) {
	if len(*rest) < 4 {
		return nil, false
	}
	n := binary.BigEndian.Uint32((*rest)[:4])
	*rest = (*rest)[4:]
	if uint64(n) > uint64(len(*rest)) {
		return nil, false
	}
	v := (*rest)[:n]
	*rest = (*rest)[n:]
	return v, true
}
func validPublicWire(rest []byte) bool {
	name, ok := wireField(&rest)
	if !ok || string(name) != "ssh-ed25519" {
		return false
	}
	key, ok := wireField(&rest)
	return ok && len(key) == 32 && len(rest) == 0
}
func validPrivateKey(data []byte) bool {
	const begin = "-----BEGIN OPENSSH " + "PRIVATE KEY-----\n"
	const end = "\n-----END OPENSSH PRIVATE KEY-----"
	s := strings.TrimSuffix(string(data), "\n")
	if !strings.HasPrefix(s, begin) || !strings.HasSuffix(s, end) {
		return false
	}
	encoded := strings.ReplaceAll(s[len(begin):len(s)-len(end)], "\n", "")
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || base64.StdEncoding.EncodeToString(raw) != encoded || !bytes.HasPrefix(raw, []byte("openssh-key-v1\x00")) {
		return false
	}
	rest := raw[len("openssh-key-v1\x00"):]
	cipher, ok := wireField(&rest)
	if !ok || string(cipher) != "none" {
		return false
	}
	kdf, ok := wireField(&rest)
	if !ok || string(kdf) != "none" {
		return false
	}
	options, ok := wireField(&rest)
	if !ok || len(options) != 0 || len(rest) < 4 || binary.BigEndian.Uint32(rest[:4]) != 1 {
		return false
	}
	rest = rest[4:]
	public, ok := wireField(&rest)
	if !ok || !validPublicWire(public) {
		return false
	}
	private, ok := wireField(&rest)
	if !ok || len(rest) != 0 || len(private)%8 != 0 || len(private) < 8 || !bytes.Equal(private[:4], private[4:8]) {
		return false
	}
	private = private[8:]
	typ, ok := wireField(&private)
	if !ok || string(typ) != "ssh-ed25519" {
		return false
	}
	pub, ok := wireField(&private)
	if !ok || len(pub) != 32 {
		return false
	}
	pubRest := public
	wireField(&pubRest)
	pubKey, ok := wireField(&pubRest)
	if !ok || !bytes.Equal(pubKey, pub) {
		return false
	}
	key, ok := wireField(&private)
	if !ok || len(key) != 64 || !bytes.Equal(key[32:], pub) {
		return false
	}
	if _, ok = wireField(&private); !ok || len(private) > 8 {
		return false
	}
	for i, c := range private {
		if c != byte(i+1) {
			return false
		}
	}
	return true
}
