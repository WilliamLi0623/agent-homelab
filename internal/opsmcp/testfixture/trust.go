// Package testfixture supplies synthetic trust files to offline tests only.
package testfixture

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func PublicKey(seed byte) string {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	if seed != 0 {
		b := make([]byte, ed25519.SeedSize)
		b[0] = seed
		key = ed25519.NewKeyFromSeed(b).Public().(ed25519.PublicKey)
	}
	wire := []byte{}
	for _, field := range [][]byte{[]byte("ssh-ed25519"), key} {
		wire = binary.BigEndian.AppendUint32(wire, uint32(len(field)))
		wire = append(wire, field...)
	}
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(wire)
}

// TrustFiles creates a private bundle. Nothing is enrolled or contacted.
func TrustFiles(t testing.TB, worker string) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Unix(0, 0), NotAfter: time.Unix(4102444800, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, public, private)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	bindings, _ := json.Marshal([]map[string]any{{"vmid": 3000, "host": worker, "public_key": PublicKey(0)}})
	custody := filepath.Join(dir, "custody")
	if err := os.Mkdir(custody, 0700); err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		"HOMELAB_OPS_MCP_WORKER_HOSTS_FILE":    write("bindings.json", bindings),
		"HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE": write("known_hosts", []byte(worker+" "+PublicKey(0)+"\n")),
		"HOMELAB_OPS_MCP_SSH_IDENTITY_FILE":    write("identity", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: identity})),
		"HOMELAB_OPS_MCP_SSH_LOGIN_FILE":       write("login", []byte("worker\n")),
		"HOMELAB_OPS_MCP_PVE_CA_FILE":          write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		"HOMELAB_OPS_MCP_CUSTODY_ROOT":         custody,
	}
}
