package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
)

func TestProductionExecutionConfigurationMissingBeforeDatabase(t *testing.T) {
	setControllerEnvironment(t)
	setRequestAuthTestEnvironment(t)
	fixedWorkerEnvironment(t)
	t.Setenv("CODEX_CONTROLLER_EXECUTION_CONFIG", "")
	path := filepath.Join(t.TempDir(), "must-not-create.sqlite")
	locked := false
	_, closeStore, err := newHandlerFromEnvironmentWithLock(path, func(string) error { locked = true; return nil })
	if closeStore != nil {
		closeStore()
	}
	if err == nil || locked {
		t.Fatalf("production execution was not configured before admission: err=%v locked=%v", err, locked)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("unconfigured production startup created SQLite")
	}
}

func executionFixture(t *testing.T) (string, executionConfiguration) {
	t.Helper()
	fixedWorkerEnvironment(t)
	if runtime.GOOS != "linux" {
		t.Skip("production execution assembly requires Linux")
	}
	root := t.TempDir()
	for _, name := range []string{"source-scratch", "custody", "repository"} {
		if err := os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	git, err = filepath.EvalSymlinks(git)
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := exec.LookPath("prlimit")
	if err != nil {
		t.Fatal(err)
	}
	limiter, err = filepath.EvalSymlinks(limiter)
	if err != nil {
		t.Fatal(err)
	}
	settings := executionConfiguration{Version: 1, MasterKeyFile: filepath.Join(root, "master"), KeyID: "fixture-key", SourcePolicyFile: filepath.Join(root, "source.json"), CustodyRoot: filepath.Join(root, "custody"), CustodyGitBinary: git,
		Worker: workerDeployment{ControlRoot: "/var/lib/codex-worker/control", PolicyPath: "/etc/codex-worker/source.json", PolicySecretName: "worker-source-policy", PolicySecretKey: "policy.json", AuthorName: "Test Worker", AuthorEmail: "worker@users.noreply.github.com"}}
	// Synthetic key material is never used by a deployed service.
	if err := os.WriteFile(settings.MasterKeyFile, bytes.Repeat([]byte{0x5a}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	policy := repositorysource.SourcePolicy{GitBinary: git, ResourceLimiterBinary: limiter, ScratchRoot: filepath.Join(root, "source-scratch"), Repositories: map[string]repositorysource.Source{"owner/repo": {Transport: "file", Location: filepath.Join(root, "repository"), AllowFile: true}}}
	encoded, _ := json.Marshal(policy)
	if err := os.WriteFile(settings.SourcePolicyFile, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "execution.json")
	writeExecutionFixture(t, path, settings)
	return path, settings
}

func writeExecutionFixture(t *testing.T, path string, settings executionConfiguration) {
	t.Helper()
	data, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestExecutionRuntimeValidatesPrivateConfigurationBeforeSQLite(t *testing.T) {
	for _, failure := range []string{"missing", "wide-mode", "symlink", "hardlink", "wrong-owner", "malformed", "duplicate", "unknown-field", "bad-version", "missing-master", "short-master", "empty-key-id", "bad-worker-path", "bad-secret-name", "bad-author", "overlap", "database-under-custody", "source-policy-malformed", "source-policy-empty"} {
		t.Run(failure, func(t *testing.T) {
			setControllerEnvironment(t)
			setRequestAuthTestEnvironment(t)
			path, settings := executionFixture(t)
			database := filepath.Join(filepath.Dir(path), "untouched.sqlite")
			owner := uint32(os.Geteuid())
			switch failure {
			case "missing":
				path += ".missing"
			case "wide-mode":
				if err := os.Chmod(path, 0644); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				link := path + ".link"
				if err := os.Symlink(path, link); err != nil {
					t.Fatal(err)
				}
				path = link
			case "hardlink":
				if err := os.Link(path, path+".second"); err != nil {
					t.Fatal(err)
				}
			case "wrong-owner":
				owner++
			case "malformed":
				if err := os.WriteFile(path, []byte(`{"private":"credential-fixture"`), 0600); err != nil {
					t.Fatal(err)
				}
			case "duplicate":
				if err := os.WriteFile(path, []byte(`{"version":1,"Version":1}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "unknown-field":
				if err := os.WriteFile(path, []byte(`{"version":1,"owner_uid":0}`), 0600); err != nil {
					t.Fatal(err)
				}
			case "bad-version":
				settings.Version = 2
				writeExecutionFixture(t, path, settings)
			case "missing-master":
				settings.MasterKeyFile += ".missing"
				writeExecutionFixture(t, path, settings)
			case "short-master":
				if err := os.WriteFile(settings.MasterKeyFile, []byte("credential-fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			case "empty-key-id":
				settings.KeyID = ""
				writeExecutionFixture(t, path, settings)
			case "bad-worker-path":
				settings.Worker.ControlRoot = "/workspace/control"
				writeExecutionFixture(t, path, settings)
			case "bad-secret-name":
				settings.Worker.PolicySecretName = "invalid/name"
				writeExecutionFixture(t, path, settings)
			case "bad-author":
				settings.Worker.AuthorEmail = "person@example.invalid"
				writeExecutionFixture(t, path, settings)
			case "overlap":
				settings.CustodyRoot = filepath.Join(filepath.Dir(path), "source-scratch")
				writeExecutionFixture(t, path, settings)
			case "database-under-custody":
				database = filepath.Join(settings.CustodyRoot, "db.sqlite")
			case "source-policy-malformed":
				if err := os.WriteFile(settings.SourcePolicyFile, []byte("credential-fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			case "source-policy-empty":
				if err := os.WriteFile(settings.SourcePolicyFile, []byte(`{}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			options := controllerAssemblyOptions{prepare: func(db string, cfg *environmentConfig) (*preparedExecution, error) {
				return loadPreparedExecution(path, db, cfg, owner)
			}}
			locked := false
			_, closeStore, err := newHandlerFromEnvironmentWithLock(database, func(string) error { locked = true; return nil }, options)
			if closeStore != nil {
				closeStore()
			}
			if !errors.Is(err, errExecutionConfiguration) || locked || strings.Contains(err.Error(), "credential-fixture") {
				t.Fatalf("invalid configuration reached admission or disclosed input: %v locked=%v", err, locked)
			}
			// Each refusal names the failed check, never the path or contents.
			if want := executionRefusalReasons[failure]; want == "" || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), filepath.Dir(path)) {
				t.Fatalf("refusal = %q, want check %q without the path", err, want)
			}
			if _, err := os.Stat(database); !os.IsNotExist(err) {
				t.Fatal("SQLite created")
			}
		})
	}
}

var executionRefusalReasons = map[string]string{
	"missing":                 "execution config file: file is missing",
	"wide-mode":               "execution config file: mode must be exactly 0600",
	"symlink":                 "execution config file: final path component is a symlink",
	"hardlink":                "execution config file: must have exactly one link",
	"wrong-owner":             "execution config file: owner",
	"malformed":               "execution config: not strict JSON",
	"duplicate":               "execution config: not strict JSON",
	"unknown-field":           "execution config: unknown field, wrong type or trailing data",
	"bad-version":             "execution config: unsupported version",
	"missing-master":          "worker control signer",
	"short-master":            "worker control signer",
	"empty-key-id":            "worker control signer",
	"bad-worker-path":         "worker control root or policy path",
	"bad-secret-name":         "worker policy secret reference",
	"bad-author":              "worker result author",
	"overlap":                 "custody root and source scratch root overlap",
	"database-under-custody":  "database or configuration file inside custody or scratch root",
	"source-policy-malformed": "source policy: not strict JSON",
	"source-policy-empty":     "source policy: no repositories or invalid scratch root",
}

func TestExecutionRuntimeConstructsControlledBackendWithExplicitTestOwner(t *testing.T) {
	setControllerEnvironment(t)
	token := setRequestAuthTestEnvironment(t)
	path, _ := executionFixture(t)
	options := controllerAssemblyOptions{prepare: func(db string, cfg *environmentConfig) (*preparedExecution, error) {
		return loadPreparedExecution(path, db, cfg, uint32(os.Geteuid()))
	}}
	handler, closeStore, err := newHandlerFromEnvironmentWithLock(filepath.Join(t.TempDir(), "controlled.sqlite"), func(string) error { return nil }, options)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStore()
	for _, endpoint := range []string{"/v1/ready", "/v1/tasks"} {
		r := httptest.NewRequest(http.MethodGet, endpoint, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("configured %s: %d %s", endpoint, w.Code, w.Body.String())
		}
	}
}

func TestProductionExecutionLoaderRejectsNonRootOwnedConfig(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("non-root fixture ownership check")
	}
	setControllerEnvironment(t)
	setRequestAuthTestEnvironment(t)
	path, _ := executionFixture(t)
	t.Setenv("CODEX_CONTROLLER_EXECUTION_CONFIG", path)
	database := filepath.Join(t.TempDir(), "not-opened.sqlite")
	locked := false
	_, closeStore, err := newHandlerFromEnvironmentWithLock(database, func(string) error { locked = true; return nil })
	if closeStore != nil {
		closeStore()
	}
	if !errors.Is(err, errExecutionConfiguration) || locked {
		t.Fatalf("production owner requirement bypassed: %v locked=%v", err, locked)
	}
}

func TestExecutionRuntimeRejectsDatabaseAliasesBeforeLock(t *testing.T) {
	for _, location := range []string{"custody", "source-scratch", "disjoint"} {
		for _, existing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/existing=%t", location, existing), func(t *testing.T) {
				setControllerEnvironment(t)
				setRequestAuthTestEnvironment(t)
				path, _ := executionFixture(t)
				target := filepath.Join(filepath.Dir(path), location)
				if location == "disjoint" {
					if err := os.Mkdir(target, 0700); err != nil {
						t.Fatal(err)
					}
				}
				alias := filepath.Join(filepath.Dir(path), "database-alias")
				if err := os.Symlink(target, alias); err != nil {
					t.Fatal(err)
				}
				database := filepath.Join(alias, "controller.sqlite")
				if existing {
					if err := os.WriteFile(database, nil, 0600); err != nil {
						t.Fatal(err)
					}
				}
				locked := false
				options := controllerAssemblyOptions{prepare: func(db string, cfg *environmentConfig) (*preparedExecution, error) {
					return loadPreparedExecution(path, db, cfg, uint32(os.Geteuid()))
				}}
				_, closeStore, err := newHandlerFromEnvironmentWithLock(database, func(string) error { locked = true; return nil }, options)
				if closeStore != nil {
					closeStore()
				}
				if location == "disjoint" {
					if err != nil || !locked {
						t.Fatalf("disjoint control: err=%v lock=%v", err, locked)
					}
					return
				}
				if !errors.Is(err, errExecutionConfiguration) || locked {
					t.Fatalf("database alias reached lock/SQLite: err=%v lock=%v", err, locked)
				}
				info, statErr := os.Stat(database)
				if existing && (statErr != nil || info.Size() != 0) || !existing && !os.IsNotExist(statErr) {
					t.Fatal("preflight changed database")
				}
			})
		}
	}
}

func TestExecutionRuntimeRejectsDatabasePathInterpretationAliases(t *testing.T) {
	for _, kind := range []string{"parent-after-symlink", "dsn-query"} {
		t.Run(kind, func(t *testing.T) {
			setControllerEnvironment(t)
			setRequestAuthTestEnvironment(t)
			path, settings := executionFixture(t)
			target := filepath.Join(settings.CustodyRoot, "controller.sqlite")
			alias := filepath.Join(filepath.Dir(path), "database-link")
			database := ""
			if kind == "parent-after-symlink" {
				child := filepath.Join(settings.CustodyRoot, "child")
				if err := os.Mkdir(child, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(child, alias); err != nil {
					t.Fatal(err)
				}
				database = alias + "/../controller.sqlite"
			} else {
				if err := os.WriteFile(target, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, alias); err != nil {
					t.Fatal(err)
				}
				database = alias + "?mode=rwc"
			}
			locked := false
			options := controllerAssemblyOptions{prepare: func(db string, cfg *environmentConfig) (*preparedExecution, error) {
				return loadPreparedExecution(path, db, cfg, uint32(os.Geteuid()))
			}}
			_, closeStore, err := newHandlerFromEnvironmentWithLock(database, func(string) error { locked = true; return nil }, options)
			if closeStore != nil {
				closeStore()
			}
			if !errors.Is(err, errExecutionConfiguration) || locked {
				t.Errorf("ambiguous path reached lock/SQLite: %v locked=%v", err, locked)
			}
			info, statErr := os.Stat(target)
			if kind == "dsn-query" {
				if statErr != nil || info.Size() != 0 {
					t.Error("database changed")
				}
			} else if !os.IsNotExist(statErr) {
				t.Error("database created")
			}
		})
	}
}

func TestExecutionRuntimeRequiresFilesystemDatabaseBeforeLock(t *testing.T) {
	for _, database := range []string{"", ":memory:", "file::memory:?cache=shared"} {
		t.Run(database, func(t *testing.T) {
			setControllerEnvironment(t)
			setRequestAuthTestEnvironment(t)
			path, _ := executionFixture(t)
			locked := false
			options := controllerAssemblyOptions{prepare: func(db string, cfg *environmentConfig) (*preparedExecution, error) {
				return loadPreparedExecution(path, db, cfg, uint32(os.Geteuid()))
			}}
			_, closeStore, err := newHandlerFromEnvironmentWithLock(database, func(string) error { locked = true; return nil }, options)
			if closeStore != nil {
				closeStore()
			}
			if !errors.Is(err, errExecutionConfiguration) || locked {
				t.Errorf("non-filesystem database passed preflight: err=%v locked=%v", err, locked)
			}
		})
	}
}
