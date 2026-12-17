package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

func TestX2CommandChild(t *testing.T) {
	t.Parallel()
	if os.Getenv("X2_COMMAND_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			main()
			os.Exit(0)
		}
	}
	os.Exit(99)
}

func x2Command(t *testing.T, path string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestX2CommandChild$", "--"}, args...)...)
	cmd.Env = append(os.Environ(), "X2_COMMAND_CHILD=1", "HOMELAB_OPS_MCP_STATE_PATH="+path)
	var out, errOut bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	code := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	return code, out.String(), errOut.String()
}

func TestX2InitializeCommand(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "journal.json")
	code, out, errOut := x2Command(t, path, "initialize-journal")
	if code != 0 || out != "journal_initialized\n" || errOut != "" {
		t.Fatalf("bootstrap: code=%d output=%q stderr=%q", code, out, errOut)
	}
	var j struct {
		Version    int
		Generation uint64
		Gate       string
		Operations map[string]json.RawMessage
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &j) != nil || j.Version != 3 || j.Generation != 1 || j.Gate != "active" || j.Operations == nil || len(j.Operations) != 0 {
		t.Fatal("invalid initial journal", err)
	}
	cfg := opsmcp.Config{StatePath: path, ClientGeneration: 1}
	if err := opsmcp.NewServer(nil, nil, cfg, opsmcp.NullAudit()).CheckAdmission(); err != nil {
		t.Fatal("initial witness invalid", err)
	}
	lock, _ := os.ReadFile(path + ".lock")
	info, _ := os.Stat(path + ".lock")
	code, out, errOut = x2Command(t, path, "initialize-journal")
	after, _ := os.ReadFile(path)
	afterLock, _ := os.ReadFile(path + ".lock")
	afterInfo, _ := os.Stat(path + ".lock")
	if code != 78 || out != "" || errOut != "homelab-ops-mcp: admission_refused: initialization_requires_empty_directory\n" || !bytes.Equal(data, after) || !bytes.Equal(lock, afterLock) || !os.SameFile(info, afterInfo) {
		t.Fatal("second bootstrap did not retain evidence")
	}
	for _, name := range []string{path, path + ".lock"} {
		info, err := os.Stat(name)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("wrong evidence mode", err)
		}
	}
	// Initializing one path must not silently bootstrap a different server path.
	other := filepath.Join(t.TempDir(), "journal.json")
	cfg.StatePath = other
	if err := opsmcp.NewServer(nil, nil, cfg, opsmcp.NullAudit()).CheckAdmission(); err == nil {
		t.Fatal("server admitted missing journal")
	}
	entries, _ := os.ReadDir(filepath.Dir(other))
	if len(entries) != 0 {
		t.Fatal("server created journal evidence")
	}
	// With a retained lock but no journal, admission must report the precise
	// missing-journal refusal rather than manufacturing generation 1.
	if err := os.WriteFile(other+".lock", nil, 0600); err != nil {
		t.Fatal(err)
	}
	var refusal *opsmcp.AdmissionError
	if err := opsmcp.NewServer(nil, nil, cfg, opsmcp.NullAudit()).CheckAdmission(); !errors.As(err, &refusal) || refusal.Reason != "missing_journal" {
		t.Fatal("missing journal was not refused", err)
	}
	if _, err := os.Stat(other); !os.IsNotExist(err) {
		t.Fatal("server bootstrapped the other path")
	}
}

func TestX2InitializeRefusals(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"nonempty", "existing-journal", "symlink-dir", "symlink-ancestor", "symlink-journal", "mode", "missing-directory", "relative", "wrong-name", "empty"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "journal.json")
			switch name {
			case "nonempty":
				if err := os.WriteFile(filepath.Join(dir, "retained"), []byte("synthetic"), 0600); err != nil {
					t.Fatal(err)
				}
			case "existing-journal":
				if err := opsmcp.InitializeJournal(path); err != nil {
					t.Fatal(err)
				}
			case "symlink-dir", "symlink-ancestor":
				target := t.TempDir()
				if err := os.Chmod(target, 0700); err != nil {
					t.Fatal(err)
				}
				link := filepath.Join(dir, "link")
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				path = filepath.Join(link, "journal.json")
				if name == "symlink-ancestor" {
					if err := os.Mkdir(filepath.Join(target, "child"), 0700); err != nil {
						t.Fatal(err)
					}
					path = filepath.Join(link, "child", "journal.json")
				}
			case "symlink-journal":
				if err := os.Symlink(filepath.Join(t.TempDir(), "absent"), path); err != nil {
					t.Fatal(err)
				}
			case "mode":
				if err := os.Chmod(dir, 0755); err != nil {
					t.Fatal(err)
				}
			case "missing-directory":
				path = filepath.Join(dir, "absent", "journal.json")
			case "relative":
				path = "journal.json"
			case "wrong-name":
				path = filepath.Join(dir, "other.json")
			case "empty":
				path = ""
			}
			code, out, errOut := x2Command(t, path, "initialize-journal")
			if code == 0 || out != "" || bytes.Contains([]byte(errOut), []byte(dir)) {
				t.Fatal("unsafe bootstrap or path disclosure", code, out, errOut)
			}
		})
	}
}

func TestCommandServingArguments(t *testing.T) {
	t.Setenv("HOMELAB_OPS_MCP_PVE_BASE_URL", "")
	path := filepath.Join(t.TempDir(), "journal.json")
	// No arguments must reach serving configuration, rather than argv refusal.
	// Missing configuration keeps this check independent of deployment trust IO.
	code, out, errOut := x2Command(t, path)
	wantErr := "homelab-ops-mcp: " + opsmcp.ErrInvalidArguments.Error() + ": PVE base URL, node and SSH hosts are required\n"
	if code != 1 || out != "" || errOut != wantErr {
		t.Fatalf("serving configuration: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	code, out, errOut = x2Command(t, path, "--help")
	if code != 0 || !strings.Contains(out, "Without arguments, serves MCP over stdio") || !strings.Contains(out, "check-config") || errOut != "" {
		t.Fatalf("help: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	code, out, errOut = x2Command(t, path, "check-config")
	if code != 1 || out != "" || errOut != "check-config: refused config\n" {
		t.Fatalf("check-config configuration: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
	code, out, errOut = x2Command(t, path, "--version")
	if code != 0 || out != "homelab-ops-mcp "+version+"\n" || errOut != "" {
		t.Fatalf("version: code=%d stdout=%q stderr=%q", code, out, errOut)
	}
}

func TestX2CommandStrictArguments(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"stdio"}, {"check-config", "extra"}, {"check-config", ""}, {"check-config "}, {" check-config"}, {"initialize-journal", "extra"}, {"initialize-journal", "--path", "synthetic-private-value"}, {"unknown"}, {"--version", "extra"}, {"--help", "extra"}} {
		dir := t.TempDir()
		code, out, errOut := x2Command(t, filepath.Join(dir, "journal.json"), args...)
		if code != 2 || out != "" || errOut != "homelab-ops-mcp: unsupported arguments\n" {
			t.Fatal("argv was not refused before configuration", args, code, out, errOut)
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 0 {
			t.Fatal("argv refusal wrote state")
		}
	}
}
