package opsmcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestX5ProductionDecode(t *testing.T) {
	t.Parallel()
	r := StartRunRequest{Budget: testBudget(), WorkerID: 3000, ObjectiveSHA256: strings.Repeat("a", 64), Host: "pve-node", Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	zero := 0
	p := P3RunObservation{ProtocolVersion: 1, RequestHash: nativeRequest(r).Hash(), Attempt: 1, RunID: RunIdentity(r), State: "finished", Created: "2026-10-22T00:00:00Z", Harness: "codex", Base: r.BaseRef, ResultCommit: r.BaseRef, ExitCode: &zero, Quiescent: true}
	b, _ := json.Marshal(p)
	rec, err := decodePlatformRun(b, r)
	if err != nil || rec.Status != RunStatusDone || rec.ResultCommit != r.BaseRef {
		t.Fatal("valid terminal observation refused", err)
	}
	p.Quiescent = false
	b, _ = json.Marshal(p)
	if _, err := decodePlatformRun(b, r); err == nil {
		t.Fatal("nonquiescent terminal accepted")
	}
	found := false
	for _, tool := range ToolTable() {
		if tool.Name == "retain_run" {
			found = true
			if tool.Annotations.ReadOnlyHint {
				t.Fatal("transfer declared read-only")
			}
		}
	}
	if !found {
		t.Fatal("retain_run missing")
	}
}
