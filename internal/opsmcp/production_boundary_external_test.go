//go:build linux

package opsmcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp"
	"github.com/WilliamLi0623/agent-homelab/internal/opsmcp/testfixture"
)

type forgedContext struct {
	context.Context
	proof any
}

func (c forgedContext) Value(any) any { return c.proof }

// This external package cannot name any private authorization or transport type.
func TestX5ExportedProductionMethodsRefuse(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env := testfixture.TrustFiles(t, "worker.example.invalid")
	for k, v := range map[string]string{
		"PVE_BASE_URL": "https://pve-node.example.invalid", "PVE_NODE": "pve-node", "PVE_TOKEN": "synthetic-boundary-token",
		"SSH_HOSTS": "worker.example.invalid,vm101.example.invalid", "VM101_HOST": "vm101.example.invalid", "MAX_WORKERS": "1", "MAX_LARGE": "1", "VM101_MAX_RUNS": "0",
		"STATE_PATH": filepath.Join(dir, "journal.json"), "AUDIT_PATH": filepath.Join(dir, "audit.ndjson"), "CLIENT_GENERATION": "1",
		"SSH_BINARY": filepath.Join(dir, "ssh"), "RUN_RUNTIME_SECONDS": "60", "RUN_FILE_SIZE_BYTES": "1048576",
	} {
		env["HOMELAB_OPS_MCP_"+k] = v
	}
	marker := filepath.Join(dir, "submissions")
	if err := os.WriteFile(env["HOMELAB_OPS_MCP_SSH_BINARY"], []byte("#!/bin/sh\nprintf 'called\\n' >> '"+marker+"'\nexit 255\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg, err := opsmcp.LoadConfig(env)
	if err != nil {
		t.Fatal(err)
	}
	ssh, err := opsmcp.NewSSHExecutor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ssh.Close()
	req := opsmcp.StartRunRequest{Budget: cfg.RunBudget, WorkerID: 3000, Host: "worker.example.invalid", Harness: opsmcp.HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", ObjectiveSHA256: strings.Repeat("b", 64), CardID: "uncreated", IdempotencyKey: "uncreated:attempt:1:start"}
	id := opsmcp.RunIdentity(req)
	rec := opsmcp.RunRecord{RunID: id, CardID: req.CardID, Host: req.Host, Harness: req.Harness, Status: opsmcp.RunStatusDone, ResultCommit: req.BaseRef}
	// A request pin and deterministic identity are not an ops creation/start intent.
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(cfg.StatePath+".run-"+id, b, 0600); err != nil {
		t.Fatal(err)
	}
	calls := map[string]func(context.Context) error{
		"ValidateStart":       func(context.Context) error { return ssh.ValidateStart(req) },
		"StartRun":            func(c context.Context) error { _, e := ssh.StartRun(c, req); return e },
		"GetRun":              func(c context.Context) error { _, e := ssh.GetRun(c, id); return e },
		"FindRun":             func(c context.Context) error { _, e := ssh.FindRun(c, req); return e },
		"TailRun":             func(c context.Context) error { _, e := ssh.TailRun(c, id, 10); return e },
		"ObserveRun":          func(c context.Context) error { _, e := ssh.ObserveRun(c, id); return e },
		"ObserveEvents":       func(c context.Context) error { _, e := ssh.ObserveEvents(c, id); return e },
		"CancelRun":           func(c context.Context) error { return ssh.CancelRun(c, id, "uncreated:attempt:1:cancel") },
		"ObserveCancellation": func(c context.Context) error { _, e := ssh.ObserveCancellation(c, req); return e },
		"CollectRun":          func(c context.Context) error { _, e := ssh.CollectRun(c, id, "uncreated:attempt:1:collect"); return e },
		"Settled": func(c context.Context) error {
			ok, e := ssh.Settled(c, req, rec)
			if ok {
				t.Error("settled forged run")
			}
			return e
		},
		"CustodyReceipt": func(c context.Context) error { _, e := ssh.CustodyReceipt(c, req, rec); return e },
		"VerifyCustody":  func(c context.Context) error { return ssh.VerifyCustody(c, req, rec, opsmcp.CustodyReceipt{}) },
		"CollectCustody": func(c context.Context) error { _, e := ssh.CollectCustody(c, req, rec); return e },
	}
	typ := reflect.TypeOf(ssh)
	for i := 0; i < typ.NumMethod(); i++ {
		name := typ.Method(i).Name
		if name != "Close" && calls[name] == nil {
			t.Errorf("uncovered exported production method %s", name)
		}
	}
	for _, proof := range []struct {
		name  string
		value any
	}{{"request", req}, {"run-id", id}, {"nil", nil}} {
		for name, call := range calls {
			t.Run(proof.name+"/"+name, func(t *testing.T) {
				if err := call(forgedContext{context.Background(), proof.value}); !errors.Is(err, opsmcp.ErrUnsupportedRunContract) {
					t.Errorf("direct production entry did not refuse: %v", err)
				}
			})
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("direct production method submitted native SSH")
	}
	if _, err := os.Stat(cfg.StatePath); !os.IsNotExist(err) {
		t.Fatal("forged requests wrote an ops journal")
	}
}

func TestX5ForgedContextCannotClaimServerLock(t *testing.T) {
	t.Parallel()
	cfg := opsmcp.Config{StatePath: filepath.Join(t.TempDir(), "absent-journal.json")}
	server := opsmcp.NewServer(nil, &opsmcp.ForcedSSH{}, cfg, nil)
	_, err := server.GetRun(forgedContext{context.Background(), server}, "forged-run")
	var admission *opsmcp.AdmissionError
	if !errors.As(err, &admission) {
		t.Fatalf("caller bypassed journal admission: %v", err)
	}
}
