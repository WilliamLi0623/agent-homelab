package opsmcp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var reviewTrustInputs = []string{"WORKER_HOSTS_FILE", "SSH_KNOWN_HOSTS_FILE", "SSH_IDENTITY_FILE", "SSH_LOGIN_FILE", "PVE_CA_FILE", "CUSTODY_ROOT"}

func requireTrustRefusal(t *testing.T, err error, env map[string]string) {
	t.Helper()
	var typed *ConfigError
	if !errors.As(err, &typed) || !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("missing typed trust refusal: %v", err)
	}
	for _, value := range env {
		if len(value) > 8 && strings.Contains(err.Error(), value) {
			t.Fatal("trust refusal disclosed an input")
		}
	}
}

// Reconstruct the reviewer's writable-parent probe, with a valid control so a
// different startup refusal cannot masquerade as coverage of this defect.
func TestReviewerRefusesWritableTrustParent(t *testing.T) {
	t.Parallel()
	for _, input := range reviewTrustInputs {
		for _, mode := range []os.FileMode{0777, 0770, 0722} {
			t.Run(input+"/"+mode.String(), func(t *testing.T) {
				env := trustEnv(t)
				if _, err := LoadConfig(env); err != nil {
					t.Fatalf("valid control: %v", err)
				}
				key := "HOMELAB_OPS_MCP_" + input
				parent := filepath.Join(t.TempDir(), "untrusted-parent")
				if err := os.Mkdir(parent, 0700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(parent, "input")
				if err := os.Rename(env[key], path); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(parent, mode); err != nil {
					t.Fatal(err)
				}
				env[key] = path
				_, err := LoadConfig(env)
				requireTrustRefusal(t, err, env)
			})
		}
	}
}

func TestReviewKnownHostsEnvironmentExpansion(t *testing.T) {
	t.Parallel()
	for _, input := range reviewTrustInputs {
		for index, name := range []string{"${LANG}", "$LANG", "~", "~user", "%h", "%d", "%%"} {
			t.Run(fmt.Sprintf("%s/form-%d", input, index), func(t *testing.T) {
				env := trustEnv(t)
				if _, err := LoadConfig(env); err != nil {
					t.Fatalf("valid control: %v", err)
				}
				key := "HOMELAB_OPS_MCP_" + input
				path := filepath.Join(filepath.Dir(env[key]), name)
				if err := os.Rename(env[key], path); err != nil {
					t.Fatal(err)
				}
				env[key] = path
				_, err := LoadConfig(env)
				requireTrustRefusal(t, err, env)
			})
		}
	}
}

// The wrapper evaluates the actual production argv and environment, without
// connecting, resolving a host or authenticating. Filter stdout to stay bounded.
func TestReviewActualSSHCommandPathExpansion(t *testing.T) {
	realSSH, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH is unavailable")
	}
	env := trustEnv(t)
	shim := filepath.Join(t.TempDir(), "ssh-effective-config")
	script := "#!/bin/sh\n" + remoteQuote(realSSH) + " -G \"$@\" > " + remoteQuote(shim+".out") + " || exit $?\n" +
		"/usr/bin/awk '$1 == \"userknownhostsfile\" || $1 == \"identityfile\" {print}' " + remoteQuote(shim+".out") + "\n"
	if err := os.WriteFile(shim, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	env["HOMELAB_OPS_MCP_SSH_BINARY"] = shim
	t.Setenv("LANG", "synthetic-ambient-language")
	cfg, err := LoadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newFixtureSSHExecutor(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.command(context.Background(), StartRunRequest{Host: "worker.example.invalid"}, "status")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatal("unexpected effective SSH path shape")
		}
		key := map[string]string{"userknownhostsfile": "SSH_KNOWN_HOSTS_FILE", "identityfile": "SSH_IDENTITY_FILE"}[fields[0]]
		if key == "" || seen[key] {
			t.Fatal("unexpected effective SSH trust source")
		}
		seen[key] = true
		original := env["HOMELAB_OPS_MCP_"+key]
		if fields[1] == original {
			t.Error("OpenSSH still receives the original, replaceable path")
		}
		want, err := os.ReadFile(original)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(fields[1])
		if err != nil || string(got) != string(want) {
			t.Fatal("OpenSSH effective path does not select the validated bytes")
		}
		info, err := os.Stat(filepath.Dir(fields[1]))
		if err != nil || info.Mode().Perm() != 0700 {
			t.Fatal("SSH snapshot parent is not private")
		}
	}
	if len(seen) != 2 {
		t.Fatal("missing effective SSH paths")
	}
}

func TestReviewTrustReplacementBeforeUse(t *testing.T) {
	t.Parallel()
	for _, input := range reviewTrustInputs {
		for _, mutation := range []string{"same-bytes-inode", "symlink", "in-place", "ancestor"} {
			t.Run(input+"/"+mutation, func(t *testing.T) {
				env := trustEnv(t)
				marker := filepath.Join(t.TempDir(), "ssh-effect")
				binary := filepath.Join(t.TempDir(), "fake-ssh")
				if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf called > "+remoteQuote(marker)+"\n"), 0700); err != nil {
					t.Fatal(err)
				}
				env["HOMELAB_OPS_MCP_SSH_BINARY"] = binary
				cfg, err := LoadConfig(env)
				if err != nil {
					t.Fatal(err)
				}
				s, err := newFixtureSSHExecutor(t, cfg)
				if err != nil {
					t.Fatal(err)
				}
				path := env["HOMELAB_OPS_MCP_"+input]
				if mutation == "ancestor" {
					parent := filepath.Dir(path)
					if err := os.Rename(parent, parent+"-old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(parent+"-old", parent); err != nil {
						t.Fatal(err)
					}
				} else if mutation == "in-place" {
					if input == "CUSTODY_ROOT" {
						if err := os.Chmod(path, 0755); err != nil {
							t.Fatal(err)
						}
					} else if err := os.WriteFile(path, []byte("synthetic-replacement"), 0600); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := os.Rename(path, path+"-old"); err != nil {
						t.Fatal(err)
					}
					if mutation == "symlink" {
						if err := os.Symlink(path+"-old", path); err != nil {
							t.Fatal(err)
						}
					} else if input == "CUSTODY_ROOT" {
						if err := os.Mkdir(path, 0700); err != nil {
							t.Fatal(err)
						}
					} else {
						data, err := os.ReadFile(path + "-old")
						if err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, data, 0600); err != nil {
							t.Fatal(err)
						}
					}
				}
				_, err = s.command(context.Background(), StartRunRequest{Host: "worker.example.invalid"}, "status")
				requireTrustRefusal(t, err, env)
				if _, err := os.Stat(marker); !os.IsNotExist(err) {
					t.Fatal("changed trust executed SSH")
				}
				_, err = NewSSHExecutor(cfg)
				requireTrustRefusal(t, err, env)
				pve := NewProxmoxHTTPFromConfig(cfg)
				calls := 0
				pve.client.Transport = n01RoundTripper(func(r *http.Request) (*http.Response, error) {
					calls++
					return n01Response(r, 200, nil), nil
				})
				_, err = pve.do(context.Background(), http.MethodGet, "/cluster/resources", nil)
				requireTrustRefusal(t, err, env)
				if calls != 0 {
					t.Fatal("changed trust executed PVE request")
				}
			})
		}
	}
}

func TestReviewSnapshotChangesRefuseSSH(t *testing.T) {
	t.Parallel()
	for _, mutation := range []string{"identity-inode", "known-content", "directory-inode", "directory-mode"} {
		t.Run(mutation, func(t *testing.T) {
			env := trustEnv(t)
			marker := filepath.Join(t.TempDir(), "ssh-effect")
			binary := filepath.Join(t.TempDir(), "fake-ssh")
			if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf called > "+remoteQuote(marker)+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			env["HOMELAB_OPS_MCP_SSH_BINARY"] = binary
			cfg, err := LoadConfig(env)
			if err != nil {
				t.Fatal(err)
			}
			s, err := newFixtureSSHExecutor(t, cfg)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(s.trust.knownHosts)
			switch mutation {
			case "identity-inode":
				data, err := os.ReadFile(s.trust.identity)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(s.trust.identity, s.trust.identity+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(s.trust.identity, data, 0600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Remove(s.trust.identity + "-old"); _ = os.Remove(dir) })
			case "known-content":
				if err := os.WriteFile(s.trust.knownHosts, []byte("synthetic-replacement"), 0600); err != nil {
					t.Fatal(err)
				}
			case "directory-mode":
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			case "directory-inode":
				if err := os.Rename(dir, dir+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"identity", "known_hosts"} {
					if err := os.Rename(filepath.Join(dir+"-old", name), filepath.Join(dir, name)); err != nil {
						t.Fatal(err)
					}
				}
				t.Cleanup(func() {
					_ = os.Remove(filepath.Join(dir, "identity"))
					_ = os.Remove(filepath.Join(dir, "known_hosts"))
					_ = os.Remove(dir)
					_ = os.Remove(dir + "-old")
				})
			}
			_, err = s.command(context.Background(), StartRunRequest{Host: "worker.example.invalid"}, "status")
			requireTrustRefusal(t, err, env)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Fatal("changed snapshot executed SSH")
			}
			_ = s.Close()
		})
	}
}

func TestReviewCAMalformedPrefix(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"invalid-valid", "valid-invalid", "invalid-only", "nested-begin"} {
		t.Run(kind, func(t *testing.T) {
			env := trustEnv(t)
			if _, err := LoadConfig(env); err != nil {
				t.Fatalf("valid control: %v", err)
			}
			path := env["HOMELAB_OPS_MCP_PVE_CA_FILE"]
			valid, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			bad := "-----BEGIN CERTIFICATE-----\n!invalid-base64!\n-----END CERTIFICATE-----\n"
			data := map[string]string{"invalid-valid": bad + string(valid), "valid-invalid": string(valid) + bad, "invalid-only": bad, "nested-begin": "-----BEGIN CERTIFICATE-----\n" + string(valid)}[kind]
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			_, err = LoadConfig(env)
			requireTrustRefusal(t, err, env)
		})
	}
}

func TestReviewerRefusesCustodyUnderJournalRoot(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"STATE_PATH", "AUDIT_PATH"} {
		t.Run(input, func(t *testing.T) {
			env := trustEnv(t)
			if _, err := LoadConfig(env); err != nil {
				t.Fatalf("valid control: %v", err)
			}
			env["HOMELAB_OPS_MCP_"+input] = "/synthetic-record"
			_, err := LoadConfig(env)
			requireTrustRefusal(t, err, env)
		})
	}
}
