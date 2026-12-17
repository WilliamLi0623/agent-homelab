package opsmcp

import (
	"context"
	"crypto"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

func trustEnv(t *testing.T) map[string]string {
	t.Helper()
	env := hermesBindings(t.TempDir(), "/usr/bin/ssh")
	env["HOMELAB_OPS_MCP_VM101_MAX_RUNS"] = "0"
	for k, v := range testfixture.TrustFiles(t, "worker.example.invalid") {
		env[k] = v
	}
	return env
}

// Old transport fakes supplied nonexistent paths. Give those fixtures genuine
// synthetic trust while retaining their fake transport/request configuration.
func newFixtureSSHExecutor(t *testing.T, cfg Config) (*ForcedSSH, error) {
	t.Helper()
	if cfg.trust == nil {
		loaded, err := LoadConfig(trustEnv(t))
		if err != nil {
			return nil, err
		}
		cfg.trust, cfg.sshTrust = loaded.trust, loaded.sshTrust
	}
	s, err := NewSSHExecutor(cfg)
	if err == nil {
		t.Cleanup(func() { _ = s.Close() })
	}
	return s, err
}

func TestX1TrustRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]func(map[string]string){}
	put := func(e map[string]string, key, s string) {
		t.Helper()
		if err := os.WriteFile(e["HOMELAB_OPS_MCP_"+key], []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	binding := func(id int, host string) string {
		b, _ := json.Marshal([]map[string]any{{"vmid": id, "host": host, "public_key": testfixture.PublicKey(0)}})
		return string(b)
	}
	for _, id := range []int{101, 210, 2999, 3900, 3901, 3902, 3990, 4000, 4999, 5000} {
		cases[fmt.Sprintf("vmid-%d", id)] = func(e map[string]string) { put(e, "WORKER_HOSTS_FILE", binding(id, "worker.example.invalid")) }
	}
	for _, host := range []string{"absent.example.invalid", "vm101.example.invalid", "worker@" + "worker.example.invalid"} {
		cases["host-"+host] = func(e map[string]string) { put(e, "WORKER_HOSTS_FILE", binding(3000, host)) }
	}
	cases["duplicate-vmid"] = func(e map[string]string) {
		e["HOMELAB_OPS_MCP_SSH_HOSTS"] += ",other.example.invalid"
		put(e, "SSH_KNOWN_HOSTS_FILE", "other.example.invalid "+testfixture.PublicKey(0)+"\n")
		put(e, "WORKER_HOSTS_FILE", `[`+strings.Trim(binding(3000, "worker.example.invalid"), "[]")+`,`+strings.Trim(binding(3000, "other.example.invalid"), "[]")+`]`)
	}
	cases["duplicate-host"] = func(e map[string]string) {
		put(e, "WORKER_HOSTS_FILE", `[`+strings.Trim(binding(3000, "worker.example.invalid"), "[]")+`,`+strings.Trim(binding(3001, "worker.example.invalid"), "[]")+`]`)
	}
	for name, line := range map[string]string{
		"mismatch":  "worker.example.invalid " + testfixture.PublicKey(1),
		"extra":     "worker.example.invalid " + testfixture.PublicKey(0) + "\nextra.example.invalid " + testfixture.PublicKey(0),
		"hashed":    "|1|YWJj|ZGVm " + testfixture.PublicKey(0),
		"ca":        "@cert-authority worker.example.invalid " + testfixture.PublicKey(0),
		"revoked":   "@revoked worker.example.invalid " + testfixture.PublicKey(0),
		"wildcard":  "*.example.invalid " + testfixture.PublicKey(0),
		"host-list": "worker.example.invalid,extra.example.invalid " + testfixture.PublicKey(0),
		"duplicate": "worker.example.invalid " + testfixture.PublicKey(0) + "\nworker.example.invalid " + testfixture.PublicKey(0),
	} {
		cases["known-"+name] = func(e map[string]string) { put(e, "SSH_KNOWN_HOSTS_FILE", line+"\n") }
	}
	for _, key := range []string{"WORKER_HOSTS_FILE", "SSH_KNOWN_HOSTS_FILE", "SSH_IDENTITY_FILE", "SSH_LOGIN_FILE", "PVE_CA_FILE", "CUSTODY_ROOT"} {
		cases[key+"-missing"] = func(e map[string]string) { delete(e, "HOMELAB_OPS_MCP_"+key) }
		cases[key+"-symlink"] = func(e map[string]string) {
			p := e["HOMELAB_OPS_MCP_"+key]
			if err := os.Symlink(p, p+"-link"); err != nil {
				t.Fatal(err)
			}
			e["HOMELAB_OPS_MCP_"+key] = p + "-link"
		}
		for _, mode := range []os.FileMode{0640, 0644, 0660, 0666, 0750, 0755} {
			cases[fmt.Sprintf("%s-%o", key, mode)] = func(e map[string]string) {
				if err := os.Chmod(e["HOMELAB_OPS_MCP_"+key], mode); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	cases["bad-ca"] = func(e map[string]string) { put(e, "PVE_CA_FILE", "synthetic-sensitive-ca") }
	cases["bad-login"] = func(e map[string]string) { put(e, "SSH_LOGIN_FILE", "worker@host") }
	cases["at-allowlist"] = func(e map[string]string) {
		e["HOMELAB_OPS_MCP_SSH_HOSTS"] = "worker@" + "worker.example.invalid,vm101.example.invalid"
	}
	cases["custody-journal-overlap"] = func(e map[string]string) {
		e["HOMELAB_OPS_MCP_CUSTODY_ROOT"] = filepath.Dir(e["HOMELAB_OPS_MCP_STATE_PATH"])
	}
	cases["custody-audit-overlap"] = func(e map[string]string) {
		e["HOMELAB_OPS_MCP_AUDIT_PATH"] = filepath.Join(e["HOMELAB_OPS_MCP_CUSTODY_ROOT"], "audit.ndjson")
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			env := trustEnv(t)
			marker := filepath.Join(t.TempDir(), "ssh-effects")
			env["HOMELAB_OPS_MCP_SSH_BINARY"] = filepath.Join(t.TempDir(), "fake-ssh")
			if err := os.WriteFile(env["HOMELAB_OPS_MCP_SSH_BINARY"], []byte("#!/bin/sh\nprintf 'called' > "+remoteQuote(marker)+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(env); err != nil {
				t.Fatalf("valid control: %v", err)
			}
			mutate(env)
			calls := 0
			cfg, err := LoadConfig(env)
			if err == nil {
				p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: cfg.PVEBaseURL, Client: &http.Client{Transport: n01RoundTripper(func(r *http.Request) (*http.Response, error) { calls++; return n01Response(r, 200, nil), nil })}})
				_, _ = p.ListWorkers(context.Background())
				if ssh, err := newFixtureSSHExecutor(t, cfg); err == nil {
					_, _ = ssh.FindRun(context.Background(), StartRunRequest{Host: "worker.example.invalid"})
				}
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("configuration refusal executed SSH")
			}
			var typed *ConfigError
			if !errors.As(err, &typed) || !errors.Is(err, ErrInvalidArguments) || calls != 0 {
				t.Fatalf("refusal=%v, PVE effects=%d", err, calls)
			}
			for _, v := range env {
				if len(v) > 8 && strings.Contains(err.Error(), v) {
					t.Fatal("refusal echoes an input value")
				}
			}
		})
	}
}

func TestX1PinnedSSHArgvAndFences(t *testing.T) {
	env := trustEnv(t)
	capture := filepath.Join(t.TempDir(), "argv")
	env["HOMELAB_OPS_MCP_SSH_BINARY"] = filepath.Join(t.TempDir(), "fake-ssh")
	script := "#!/bin/sh\n[ -z \"${SSH_AUTH_SOCK+x}${HOME+x}${HOMELAB_OPS_MCP_PVE_TOKEN+x}\" ] || exit 9\nprintf '%s\\n' \"$@\" > " + remoteQuote(capture) + "\n"
	if err := os.WriteFile(env["HOMELAB_OPS_MCP_SSH_BINARY"], []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSH_AUTH_SOCK", "/synthetic/agent")
	t.Setenv("HOMELAB_OPS_MCP_PVE_TOKEN", "synthetic-ambient-token")
	cfg, err := LoadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newFixtureSSHExecutor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := StartRunRequest{Host: "worker.example.invalid"}
	for _, verb := range []string{"start", "cancel", "collect"} {
		if _, err := s.command(context.Background(), r, verb); !errors.Is(err, ErrUnsupportedRunContract) {
			t.Fatalf("fence %s: %v", verb, err)
		}
	}
	if err := s.ValidateStart(r); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal("start opened")
	}
	if settled, err := s.Settled(context.Background(), r, RunRecord{}); !errors.Is(err, ErrUnsupportedRunContract) || settled {
		t.Fatal("settlement opened")
	}
	if _, err := s.CustodyReceipt(context.Background(), r, RunRecord{}); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal("custody opened")
	}
	if _, err := os.Stat(capture); !os.IsNotExist(err) {
		t.Fatal("fenced verb executed SSH")
	}
	if _, err := s.command(context.Background(), r, "status"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	expected := []string{"-F", os.DevNull, "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ForwardX11=no", "-o", "PermitLocalCommand=no",
		"-o", "ProxyCommand=none", "-o", "ProxyJump=none",
		"-o", "UserKnownHostsFile=" + s.trust.knownHosts, "-o", "GlobalKnownHostsFile=" + os.DevNull,
		"-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none", "-i", s.trust.identity, "-l", "worker",
		"-o", "CertificateFile=none", "-o", "KnownHostsCommand=none", "-o", "VerifyHostKeyDNS=no", "-o", "UpdateHostKeys=no",
		"-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ControlPersist=no", "--", r.Host,
		"'status' '--protocol-version' '1' '--run-id' '" + runIdentity(r) + "'"}
	if !reflect.DeepEqual(args, expected) {
		t.Fatal("SSH argv differs from the pinned direct-only contract")
	}
	entries, err := os.ReadDir(cfg.CustodyRoot)
	if err != nil || len(entries) != 0 {
		t.Fatal("configuration performed custody work")
	}
}

func TestX1SecureFileTypesAndFraming(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"ancestor-symlink", "hardlink", "fifo", "directory", "relative", "whitespace", "expansion", "traversal", "empty", "oversized", "duplicate-key", "folded-key", "null", "invalid-public-wire", "extra-key"} {
		t.Run(kind, func(t *testing.T) {
			env := trustEnv(t)
			k := "HOMELAB_OPS_MCP_WORKER_HOSTS_FILE"
			path := env[k]
			switch kind {
			case "ancestor-symlink":
				alias := filepath.Join(t.TempDir(), "alias")
				if err := os.Symlink(filepath.Dir(path), alias); err != nil {
					t.Fatal(err)
				}
				env[k] = filepath.Join(alias, filepath.Base(path))
			case "hardlink":
				if err := os.Link(path, path+"-alias"); err != nil {
					t.Fatal(err)
				}
			case "fifo":
				env[k] = filepath.Join(t.TempDir(), "fifo")
				if err := exec.Command("mkfifo", "-m", "600", env[k]).Run(); err != nil {
					t.Fatal(err)
				}
			case "directory":
				env[k] = t.TempDir()
			case "relative":
				env[k] = "synthetic/relative"
			case "whitespace":
				env[k] = path + " another"
			case "expansion":
				env[k] = path + "%h"
			case "traversal":
				env[k] = filepath.Dir(path) + "/../" + filepath.Base(filepath.Dir(path)) + "/" + filepath.Base(path)
			default:
				data := map[string]string{"empty": "", "oversized": strings.Repeat("x", (1<<20)+1), "duplicate-key": `[{"vmid":3000,"vmid":3001,"host":"worker.example.invalid","public_key":"x"}]`, "folded-key": `[{"VMID":3000,"host":"worker.example.invalid","public_key":"x"}]`, "null": "null", "invalid-public-wire": `[{"vmid":3000,"host":"worker.example.invalid","public_key":"ssh-ed25519 YWJj"}]`, "extra-key": `[{"vmid":3000,"host":"worker.example.invalid","public_key":"x","extra":1}]`}[kind]
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := LoadConfig(env)
			var typed *ConfigError
			if !errors.As(err, &typed) || !errors.Is(err, ErrInvalidArguments) {
				t.Fatalf("missing typed refusal: %v", err)
			}
			if strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "synthetic/") {
				t.Fatal("path leaked")
			}
		})
	}
}

func TestX1PinnedTLSAndProxyIsolation(t *testing.T) {
	env := trustEnv(t)
	cfg, err := LoadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy"} {
		t.Setenv(name, "http://proxy.example.invalid:8080")
	}
	t.Setenv("SSL_CERT_FILE", testfixture.TrustFiles(t, "other.example.invalid")["HOMELAB_OPS_MCP_PVE_CA_FILE"])
	original := http.DefaultTransport
	http.DefaultTransport = n01RoundTripper(func(*http.Request) (*http.Response, error) {
		t.Error("ambient transport used")
		return nil, ErrOutcomeUncertain
	})
	t.Cleanup(func() { http.DefaultTransport = original })
	p := NewProxmoxHTTP(ProxmoxHTTPConfig{BaseURL: cfg.PVEBaseURL, RootCAs: cfg.PVERootCAs, WorkerHosts: cfg.WorkerHosts})
	transport, ok := p.client.Transport.(*http.Transport)
	if !ok || transport.Proxy != nil || transport.TLSClientConfig == nil || transport.TLSClientConfig.InsecureSkipVerify || transport.TLSClientConfig.RootCAs == nil {
		t.Fatal("TLS trust or proxy isolation missing")
	}
	if len(transport.TLSClientConfig.RootCAs.Subjects()) != 1 {
		t.Fatal("ambient roots imported")
	}
	if p.workerHosts[3000] != cfg.WorkerHosts[3000] || !validWorkerHost(p.workerHosts[3000]) {
		t.Fatal("binding not passed to adapter")
	}
	// In-memory TLS exercises certificate verification without loopback sockets.
	caPEM, _ := os.ReadFile(env["HOMELAB_OPS_MCP_PVE_CA_FILE"])
	block, _ := pem.Decode(caPEM)
	ca, _ := x509.ParseCertificate(block.Bytes)
	identityPEM, _ := os.ReadFile(env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"])
	block, _ = pem.Decode(identityPEM)
	key, _ := x509.ParsePKCS8PrivateKey(block.Bytes)
	signer := key.(crypto.Signer)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{"pve-node.example.invalid"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, signer.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	for _, trusted := range []bool{true, false} {
		t.Run(fmt.Sprint(trusted), func(t *testing.T) {
			clientSide, serverSide := net.Pipe()
			clientSide.SetDeadline(time.Now().Add(5 * time.Second))
			serverSide.SetDeadline(time.Now().Add(5 * time.Second))
			tlsConfig := transport.TLSClientConfig.Clone()
			tlsConfig.ServerName = "pve-node.example.invalid"
			if !trusted {
				tlsConfig.RootCAs = x509.NewCertPool()
			}
			server := tls.Server(serverSide, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der, ca.Raw}, PrivateKey: key}}, MinVersion: tls.VersionTLS12})
			done := make(chan error, 1)
			go func() { done <- server.Handshake(); serverSide.Close() }()
			client := tls.Client(clientSide, tlsConfig)
			err := client.Handshake()
			clientSide.Close()
			<-done
			if (err == nil) != trusted {
				t.Fatalf("TLS verification trusted=%v: %v", trusted, err)
			}
		})
	}
	without := NewProxmoxHTTP(ProxmoxHTTPConfig{})
	if len(without.client.Transport.(*http.Transport).TLSClientConfig.RootCAs.Subjects()) != 0 {
		t.Fatal("missing CA fell back to system trust")
	}
}

func TestX1CanonicalPublicKeyFingerprints(t *testing.T) {
	t.Parallel()
	wireKey := func(fields ...[]byte) string {
		wire := []byte{}
		for _, field := range fields {
			wire = binary.BigEndian.AppendUint32(wire, uint32(len(field)))
			wire = append(wire, field...)
		}
		return string(fields[0]) + " " + base64.StdEncoding.EncodeToString(wire)
	}
	// Synthetic public material only: this test performs no enrollment.
	modulus := append([]byte{0, 128}, make([]byte, 255)...)
	modulus[len(modulus)-1] = 1
	keys := []string{testfixture.PublicKey(0), wireKey([]byte("ssh-rsa"), []byte{1, 0, 1}, modulus)}
	for _, curve := range []elliptic.Curve{elliptic.P256(), elliptic.P384(), elliptic.P521()} {
		name := map[int]string{256: "nistp256", 384: "nistp384", 521: "nistp521"}[curve.Params().BitSize]
		x, y := curve.ScalarBaseMult([]byte{1})
		keys = append(keys, wireKey([]byte("ecdsa-sha2-"+name), []byte(name), elliptic.Marshal(curve, x, y)))
	}
	for _, key := range keys {
		parts := strings.Split(key, " ")
		wire, _ := base64.StdEncoding.DecodeString(parts[1])
		sum := sha256.Sum256(wire)
		want := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
		if got, ok := publicFingerprint(key); !ok || got != want {
			t.Fatal("canonical public key fingerprint differs from SHA256 wire digest")
		}
		for _, invalid := range []string{key + " comment", key + "\n", parts[0] + " " + base64.StdEncoding.EncodeToString(append(wire, 0)), parts[0] + " " + base64.StdEncoding.EncodeToString(wire[:len(wire)-1]), "ssh-dss " + parts[1]} {
			if _, ok := publicFingerprint(invalid); ok {
				t.Fatal("noncanonical public key accepted")
			}
		}
	}
}

func TestX1TrustPathsAreNotCredentialNames(t *testing.T) {
	t.Parallel()
	for name := range testfixture.TrustFiles(t, "worker.example.invalid") {
		if credentialName(name) {
			t.Fatal("path input classified as credential", name)
		}
	}
}
