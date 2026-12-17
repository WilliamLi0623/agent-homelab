package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
)

func TestAdmissionStdioChild(t *testing.T) {
	t.Parallel()
	if os.Getenv("W7_STDIO_CHILD") == "1" {
		os.Args = os.Args[:1]
		main()
	}
}

func TestAdmissionSecondStdioClientDuringMaintenance(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	path := os.Getenv("HOMELAB_OPS_MCP_STATE_PATH")
	// This prior client was admitted while active; every later dispatch must
	// recheck the gate too, even initialize, ping and malformed tool calls.
	var env = map[string]string{}
	for _, entry := range os.Environ() {
		if key, value, ok := strings.Cut(entry, "="); ok {
			env[key] = value
		}
	}
	cfg, err := opsmcp.LoadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	prior := newBackend(opsmcp.NewServer(nil, nil, cfg, opsmcp.NullAudit()))
	if prior.server.CheckAdmission() != nil {
		t.Fatal("initial admission failed")
	}
	_, err = opsmcp.TransitionAdmission(path, opsmcp.AdmissionTransition{
		ID: "maintenance", Action: "maintenance", ExpectedGeneration: 1,
		Authorization: "synthetic-owner-receipt", JournalVersion: 3})
	if err != nil {
		t.Fatal(err)
	}
	journal, _ := os.ReadFile(path)
	lock, _ := os.ReadFile(path + ".lock")
	inode, _ := os.Stat(path + ".lock")
	for _, method := range []string{"initialize", "ping", "tools/list", "tools/call"} {
		response := prior.dispatch(rpcRequest{JSONRPC: "2.0", Method: method})
		if response.Error == nil || response.Error.Code != -32001 ||
			response.Error.Message != "admission_refused: maintenance" || !prior.uncertain {
			t.Fatal("existing stdio client was admitted", method)
		}
	}
	child := exec.Command(os.Args[0], "-test.run=^TestAdmissionStdioChild$")
	child.Env = append(os.Environ(), "W7_STDIO_CHILD=1")
	child.Stdin = strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\"}\n")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	var exit *exec.ExitError
	if err := child.Run(); !errors.As(err, &exit) || exit.ExitCode() != 78 {
		t.Fatal("stdio startup did not refuse", err)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "admission_refused: maintenance") {
		t.Fatal("unexpected startup reply")
	}
	if _, err := os.Stat(cfg.AuditPath); !os.IsNotExist(err) {
		t.Fatal("refused client created an audit sink")
	}
	afterJournal, _ := os.ReadFile(path)
	afterLock, _ := os.ReadFile(path + ".lock")
	afterInode, _ := os.Stat(path + ".lock")
	if !bytes.Equal(journal, afterJournal) || !bytes.Equal(lock, afterLock) || !os.SameFile(inode, afterInode) {
		t.Fatal("stdio refusal changed evidence")
	}
}

func TestAdmissionStaleConfiguredClientRefused(t *testing.T) {
	configureEnv(t, "https://example.invalid")
	t.Setenv("HOMELAB_OPS_MCP_CLIENT_GENERATION", "2")
	var out bytes.Buffer
	err := run(strings.NewReader(""), &out)
	var refusal *opsmcp.AdmissionError
	if !errors.As(err, &refusal) || refusal.Reason != "client_generation" || out.Len() != 0 {
		t.Fatal(err)
	}
}
