//go:build linux

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

const checkConfigOK = "check-config: ok config=true trust=true custody=true pins=true admission=true\n"

type configFixture struct {
	root, trustRoot, state string
	markers                []string
}

func newConfigFixture(t *testing.T) configFixture {
	t.Helper()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"state", "audit", "tmp"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const worker = "synthetic-check-worker.example.invalid"
	env := testfixture.TrustFiles(t, worker)
	f := configFixture{root: root, trustRoot: filepath.Dir(env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"]), state: filepath.Join(root, "state", "journal.json")}
	identity := env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"]
	private, err := os.ReadFile(identity)
	if err != nil {
		t.Fatal(err)
	}
	renamed := filepath.Join(f.trustRoot, "synthetic-check-identity-path")
	if err := os.Rename(identity, renamed); err != nil {
		t.Fatal(err)
	}
	env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"] = renamed
	// The key's generated PEM body is a distinct synthetic content marker.
	f.markers = []string{strings.Split(string(private), "\n")[1]}
	key := testfixture.PublicKey(73)
	wire, err := base64.StdEncoding.DecodeString(strings.Fields(key)[1])
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(wire)
	f.markers = append(f.markers, key, strings.Fields(key)[1], "SHA256:"+base64.RawStdEncoding.EncodeToString(digest[:]))
	for _, name := range []string{"WORKER_HOSTS_FILE", "SSH_KNOWN_HOSTS_FILE"} {
		path := env["HOMELAB_OPS_MCP_"+name]
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(data), testfixture.PublicKey(0), key)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		"STATE_PATH": f.state, "AUDIT_PATH": filepath.Join(root, "audit", "synthetic-check-audit.ndjson"), "CLIENT_GENERATION": "1",
		"SSH_BINARY": filepath.Join(root, "synthetic-check-ssh-must-not-run"), "SSH_HOSTS": worker + ",synthetic-check-protected.example.invalid", "VM101_HOST": "synthetic-check-protected.example.invalid",
		"MAX_WORKERS": "2", "MAX_LARGE": "1", "VM101_MAX_RUNS": "0", "RUN_RUNTIME_SECONDS": "60", "RUN_FILE_SIZE_BYTES": "1048576",
		"PVE_BASE_URL": "https://synthetic-check-pve.example.invalid", "PVE_NODE": "synthetic-check-node", "PVE_TOKEN": "synthetic-check-token-marker",
	} {
		env["HOMELAB_OPS_MCP_"+k] = v
	}
	for k, v := range env {
		t.Setenv(k, v)
		if len(v) > 10 {
			f.markers = append(f.markers, v)
		}
	}
	f.markers = append(f.markers, worker, "synthetic-check-pve.example.invalid", "synthetic-check-identity-path")
	t.Setenv("TMPDIR", filepath.Join(root, "tmp"))
	if err := opsmcp.InitializeJournal(f.state); err != nil {
		t.Fatal(err)
	}
	return f
}

type configTreeEntry struct {
	Mode   os.FileMode
	Size   int64
	Mtime  int64
	Digest [sha256.Size]byte
}

func configTree(t *testing.T, roots ...string) map[string]configTreeEntry {
	t.Helper()
	entries := map[string]configTreeEntry{}
	for _, root := range roots {
		err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			e := configTreeEntry{Mode: info.Mode(), Size: info.Size(), Mtime: info.ModTime().UnixNano()}
			if info.Mode().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				e.Digest = sha256.Sum256(data)
			}
			entries[path] = e
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return entries
}

func (f configFixture) check(t *testing.T, wantCode int, category string) {
	t.Helper()
	before := configTree(t, f.root, f.trustRoot)
	// Catch transient writes too: constructing and closing an SSH executor
	// would leave TMPDIR empty but still emit creation/deletion events.
	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	for path, info := range before {
		if info.Mode.IsDir() {
			if _, err := syscall.InotifyAddWatch(fd, path, syscall.IN_CREATE|syscall.IN_DELETE|syscall.IN_MOVED_FROM|syscall.IN_MOVED_TO|syscall.IN_MODIFY|syscall.IN_ATTRIB); err != nil {
				t.Fatal(err)
			}
		}
	}
	code, out, errOut := x2Command(t, f.state, "check-config")
	for _, marker := range f.markers {
		if strings.Contains(out+errOut, marker) {
			t.Fatal("deployment value escaped command output")
		}
	}
	if !reflect.DeepEqual(before, configTree(t, f.root, f.trustRoot)) {
		t.Error("check-config changed state, audit, custody, trust or temp tree")
	}
	var events [4096]byte
	if n, err := syscall.Read(fd, events[:]); n > 0 || !errors.Is(err, syscall.EAGAIN) {
		t.Errorf("check-config emitted filesystem mutation events: count=%d error=%v", n, err)
	}
	entries, err := os.ReadDir(os.Getenv("TMPDIR"))
	if err != nil || len(entries) != 0 {
		t.Fatal("check-config left temporary files", err)
	}
	wantOut, wantErr := checkConfigOK, ""
	if wantCode != 0 {
		wantOut, wantErr = "", "check-config: refused "+category+"\n"
	}
	if code != wantCode || out != wantOut || errOut != wantErr {
		t.Errorf("code=%d stdout=%q stderr=%q; want code=%d category=%s", code, out, errOut, wantCode, category)
	}
}

func TestCheckConfigCommand(t *testing.T) {
	for _, name := range []string{"ready", "missing-input", "identity-mode", "identity-owner", "symlink-ancestor", "known-host-mismatch", "invalid-ca", "custody-mode", "custody-journal-overlap", "custody-audit-overlap", "generation", "maintenance", "missing-lock", "missing-journal", "corrupt-journal", "incomplete-transition", "config-before-trust", "trust-before-admission"} {
		t.Run(name, func(t *testing.T) {
			f := newConfigFixture(t)
			code, category := 1, "config"
			var err error
			switch name {
			case "ready":
				code, category = 0, ""
			case "missing-input", "config-before-trust":
				t.Setenv("HOMELAB_OPS_MCP_PVE_TOKEN", "")
				if name == "config-before-trust" {
					t.Setenv("HOMELAB_OPS_MCP_WORKER_HOSTS_FILE", "")
				}
			case "identity-mode", "trust-before-admission":
				category = "ssh_identity"
				err = os.Chmod(os.Getenv("HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"), 0644)
				t.Setenv("HOMELAB_OPS_MCP_CLIENT_GENERATION", "2")
			case "identity-owner":
				category = "ssh_identity"
				err = os.Chown(os.Getenv("HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"), os.Geteuid()+1, -1)
				if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EINVAL) {
					t.Skip("wrong-owner fixture requires chown privilege and a mapped alternate UID")
				}
			case "symlink-ancestor":
				category = "ssh_identity"
				link := filepath.Join(f.root, "synthetic-check-link")
				err = os.Symlink(f.trustRoot, link)
				t.Setenv("HOMELAB_OPS_MCP_SSH_IDENTITY_FILE", filepath.Join(link, "synthetic-check-identity-path"))
			case "known-host-mismatch":
				category = "known_hosts"
				err = os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE"), []byte("synthetic-check-worker.example.invalid "+testfixture.PublicKey(74)+"\n"), 0600)
			case "invalid-ca":
				category = "pve_ca"
				err = os.WriteFile(os.Getenv("HOMELAB_OPS_MCP_PVE_CA_FILE"), []byte("synthetic-check-invalid-ca"), 0600)
			case "custody-mode":
				category = "custody_root"
				err = os.Chmod(os.Getenv("HOMELAB_OPS_MCP_CUSTODY_ROOT"), 0755)
			case "custody-journal-overlap", "custody-audit-overlap":
				category = "custody_root"
				path := f.state
				if name == "custody-audit-overlap" {
					path = os.Getenv("HOMELAB_OPS_MCP_AUDIT_PATH")
				}
				t.Setenv("HOMELAB_OPS_MCP_CUSTODY_ROOT", filepath.Dir(path))
			case "generation":
				code, category = 78, "client_generation"
				t.Setenv("HOMELAB_OPS_MCP_CLIENT_GENERATION", "2")
			case "maintenance":
				code, category = 78, "maintenance"
				_, err = opsmcp.TransitionAdmission(f.state, opsmcp.AdmissionTransition{ID: "check-maintenance", Action: "maintenance", ExpectedGeneration: 1, Authorization: "synthetic-check-authorization", JournalVersion: 3})
			case "missing-lock":
				code, category = 78, "lock_evidence"
				err = os.Remove(f.state + ".lock")
			case "missing-journal":
				code, category = 78, "missing_journal"
				err = os.Remove(f.state)
			case "corrupt-journal":
				code, category = 78, "journal_format"
				err = os.WriteFile(f.state, []byte("synthetic-check-invalid-journal"), 0600)
			case "incomplete-transition":
				code, category = 78, "incomplete_transition"
				err = os.WriteFile(filepath.Join(filepath.Dir(f.state), ".ops-intent-synthetic-check"), []byte("synthetic-check-intent"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.check(t, code, category)
		})
	}
}

func TestCheckConfigPinRevalidation(t *testing.T) {
	for _, name := range []string{"ready", "source-digest", "source-replacement", "source-changed-replacement"} {
		t.Run(name, func(t *testing.T) {
			if os.Getenv("X2_COMMAND_CHILD") == "1" {
				// Exercise the real command orchestration with a per-call hook.
				// Only this test binary supplies a hook; production passes nil.
				env := processEnvironment()
				changed := false
				var afterLoad func()
				if name != "ready" {
					afterLoad = func() {
						path := env["HOMELAB_OPS_MCP_SSH_IDENTITY_FILE"]
						before, err := os.Stat(path)
						if err != nil {
							t.Fatal(err)
						}
						data := []byte("synthetic-check-changed-identity")
						if name == "source-replacement" {
							data, err = os.ReadFile(path)
							if err != nil {
								t.Fatal(err)
							}
						}
						target := path
						if name != "source-digest" {
							target += "-replacement"
						}
						if err := os.WriteFile(target, data, 0600); err != nil {
							t.Fatal(err)
						}
						if target != path {
							if err := os.Rename(target, path); err != nil {
								t.Fatal(err)
							}
						}
						after, err := os.Stat(path)
						if err != nil {
							t.Fatal(err)
						}
						if os.SameFile(before, after) != (name == "source-digest") {
							t.Fatal("fixture did not preserve/replace the expected inode")
						}
						changed = true
					}
				}
				err := checkConfigWithEnvironment(env, afterLoad)
				if name != "ready" && !changed {
					t.Fatal("trust change did not run after successful LoadConfig")
				}
				// Mirror main's output branch using the real refusal classifier;
				// TestCheckConfigCommand separately exercises main itself.
				if err != nil {
					category, code := checkConfigRefusal(err)
					fmt.Fprintln(os.Stderr, "check-config: refused "+category)
					os.Exit(code)
				}
				fmt.Print(checkConfigOK)
				os.Exit(0)
			}

			f := newConfigFixture(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestCheckConfigPinRevalidation$/^"+name+"$")
			cmd.Env = append(os.Environ(), "X2_COMMAND_CHILD=1")
			var out, errOut bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errOut
			code := 0
			if err := cmd.Run(); err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatal(err)
				}
				code = exit.ExitCode()
			}
			for _, marker := range f.markers {
				if strings.Contains(out.String()+errOut.String(), marker) {
					t.Fatal("deployment value escaped command output")
				}
			}
			wantCode, wantOut, wantErr := 1, "", "check-config: refused production_pins\n"
			if name == "ready" {
				wantCode, wantOut, wantErr = 0, checkConfigOK, ""
			}
			if code != wantCode || out.String() != wantOut || errOut.String() != wantErr {
				t.Errorf("code=%d stdout=%q stderr=%q; want code=%d stdout=%q stderr=%q", code, out.String(), errOut.String(), wantCode, wantOut, wantErr)
			}
		})
	}
}

func TestCheckConfigNoNetwork(t *testing.T) {
	f := newConfigFixture(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
		t.Skip("sandbox denies loopback listener")
	}
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		count := 0
		for {
			conn, err := listener.Accept()
			if err != nil {
				done <- count
				return
			}
			count++
			conn.Close()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		if n := <-done; n != 0 {
			t.Errorf("check-config made %d network connections", n)
		}
	})
	t.Setenv("HOMELAB_OPS_MCP_PVE_BASE_URL", "https://"+listener.Addr().String())
	f.check(t, 0, "")
	t.Setenv("HOMELAB_OPS_MCP_CLIENT_GENERATION", "2")
	f.check(t, 78, "client_generation")
}
