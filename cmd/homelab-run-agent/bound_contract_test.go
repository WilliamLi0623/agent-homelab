package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/runcontract"
)

// Exercise the actual wire parser; identity comes only from supplied request bytes.
func boundWire(t *testing.T, c Command) map[string]any {
	t.Helper()
	head := branchGit(t, c.Worktree, "rev-parse", "HEAD")
	objective, err := os.ReadFile(filepath.Join(c.Worktree, "fixture.txt"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(objective)
	return map[string]any{"runtime_seconds": 60, "file_size_bytes": 1048576, "protocol_version": 1, "run_id": c.RunID, "card_id": "c1", "attempt": 1, "host": "example.invalid", "worker_id": 3000, "worktree": c.Worktree, "base": head, "objective_file": "fixture.txt", "objective_sha256": hex.EncodeToString(digest[:]), "harness": c.Harness}
}
func wireCommand(t *testing.T, request map[string]any) Command {
	t.Helper()
	b, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	c, err := ParseCommand("start --protocol-version 1 --request " + base64.RawURLEncoding.EncodeToString(b))
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func TestW1OldPeerZeroLaunch(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	old := "start --run-id " + c.RunID + " --worktree " + shellQuote(c.Worktree) + " --harness codex"
	if parsed, err := ParseCommand(old); err == nil {
		if _, err = s.Start(parsed); err == nil {
			t.Fatal("unversioned peer launched")
		}
	}
	if _, err := os.Stat(s.recordPath(c.RunID)); !os.IsNotExist(err) {
		t.Fatal("old peer created intent")
	}
	for _, version := range []string{"0", "2", "01"} {
		if _, err := ParseCommand("status --protocol-version " + version + " --run-id one"); err == nil {
			t.Fatal("incompatible version accepted")
		}
	}
}
func TestW1BoundStartAndConflicts(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	request := boundWire(t, c)
	c = wireCommand(t, request)
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	// Once a run is pinned, changing ANY execution input is a conflict.
	for field, value := range map[string]any{"card_id": "c2", "attempt": 2, "host": "pve-node", "worker_id": 3001, "worktree": c.Worktree + "-other", "base": strings.Repeat("b", 40), "objective_sha256": strings.Repeat("b", 64), "objective_file": "other.md", "harness": "opencode"} {
		t.Run(field, func(t *testing.T) {
			changed := boundWire(t, c)
			changed[field] = value
			if _, err := s.Start(wireCommand(t, changed)); err == nil {
				t.Fatal("changed request accepted")
			}
		})
	}
	out, err := s.Execute(mustVersionedRead(t, "status", c.RunID))
	if err != nil {
		t.Fatal(err)
	}
	var status map[string]any
	if json.Unmarshal([]byte(out), &status) != nil || status["attempt"] != float64(1) || status["protocol_version"] != float64(1) || len(status["request_hash"].(string)) != 64 {
		t.Fatal("missing authoritative binding")
	}
}
func mustVersionedRead(t *testing.T, action, id string) Command {
	t.Helper()
	c, e := ParseCommand(action + " --protocol-version 1 --run-id " + id)
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func TestW1WrongInputsBeforeIntent(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"base", "objective_sha256", "worktree"} {
		t.Run(field, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			r := boundWire(t, c)
			switch field {
			case "base":
				r[field] = strings.Repeat("b", 40)
			case "objective_sha256":
				r[field] = strings.Repeat("b", 64)
			case "worktree":
				r[field] = c.Worktree + "/../repo"
			}
			b, _ := json.Marshal(r)
			parsed, err := ParseCommand("start --protocol-version 1 --request " + base64.RawURLEncoding.EncodeToString(b))
			if err == nil {
				_, err = s.Start(parsed)
			}
			if err == nil {
				t.Fatal("wrong input accepted")
			}
			if _, err = os.Stat(s.recordPath(c.RunID)); !os.IsNotExist(err) {
				t.Fatal("invalid input wrote intent")
			}
		})
	}
}
func TestW1TerminalRequiresQuiescence(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	c = wireCommand(t, boundWire(t, c))
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	if _, err := s.update(c.RunID, func(r *record) error {
		r.State = "finished"
		r.Quiescent = false
		code := 0
		r.ExitCode = &code
		r.ResultCommit = r.Base
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	out, err := s.Execute(mustVersionedRead(t, "status", c.RunID))
	if err == nil && strings.Contains(out, `"state":"finished"`) {
		t.Fatal("unquiescent record exposed as terminal")
	}
	if out, err = s.Execute(mustVersionedRead(t, "collect", c.RunID)); err == nil || out != "" {
		t.Fatal("unquiescent result collected")
	}
}

// Only test fixtures may synthesize a binding. Production never upgrades legacy records.
func boundCommand(t *testing.T, c Command) Command { return wireCommand(t, boundWire(t, c)) }
func boundRecord(r record) record {
	if r.Created.IsZero() {
		r.Created = time.Now().UTC()
	}
	if r.Harness == "" {
		r.Harness = "codex"
	}
	if r.Worktree == "" {
		r.Worktree = "/work/example"
	}
	if r.Base == "" {
		r.Base = strings.Repeat("a", 40)
	}
	h := sha256.Sum256([]byte("fixture\n"))
	r.Request = runcontract.Request{Budget: runcontract.Budget{RuntimeSeconds: 60, FileSizeBytes: 1048576}, ProtocolVersion: 1, RunID: r.ID, CardID: "c1", Attempt: 1, Host: "example.invalid", WorkerID: 3000, Worktree: r.Worktree, Base: r.Base, ObjectiveFile: "fixture.txt", ObjectiveSHA256: hex.EncodeToString(h[:]), Harness: r.Harness}
	r.RequestHash = r.Request.Hash()
	return r
}

func TestW1WorkerHonorsObjectiveAndRechecksInputs(t *testing.T) {
	for _, change := range []string{"none", "objective", "base"} {
		t.Run(change, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(t.TempDir(), "prompt")
			branchHarness(t, "for arg do :; done\nprintf '%s' \"$arg\" > "+shellQuote(marker))
			if change == "objective" {
				if err := os.WriteFile(filepath.Join(c.Worktree, "fixture.txt"), []byte("changed objective\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if change == "base" {
				branchGit(t, c.Worktree, "commit", "--allow-empty", "-qm", "changed base")
			}
			err := s.Worker(c.RunID, c.Harness, c.Worktree)
			b, readErr := os.ReadFile(marker)
			if change == "none" {
				if err != nil || readErr != nil || string(b) != "fixture\n" {
					t.Fatal("exact objective not supplied", err, readErr)
				}
			} else if err == nil || !os.IsNotExist(readErr) {
				t.Fatal("changed input reached harness", err, readErr)
			}
		})
	}
}
func TestW1HostWorkerAndMalformedRequests(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	for _, field := range []string{"host", "worker_id"} {
		t.Run(field, func(t *testing.T) {
			r := boundWire(t, c)
			if field == "host" {
				r[field] = "pve-node"
			} else {
				r[field] = 3001
			}
			if _, err := s.Start(wireCommand(t, r)); err == nil {
				t.Fatal("wrong worker admitted")
			}
			if _, err := os.Stat(s.recordPath(c.RunID)); !os.IsNotExist(err) {
				t.Fatal("wrong worker wrote intent")
			}
		})
	}
	valid, _ := json.Marshal(boundWire(t, c))
	for _, b := range [][]byte{[]byte(`{}`), append(valid, []byte(`{}`)...), bytes.Replace(valid, []byte(`"attempt":1`), []byte(`"attempt":1,"attempt":1`), 1), bytes.Replace(valid, []byte(`"card_id":"c1"`), []byte(`"Card_ID":"c1"`), 1), bytes.Repeat([]byte("x"), 8193)} {
		if _, err := ParseCommand("start --protocol-version 1 --request " + base64.RawURLEncoding.EncodeToString(b)); err == nil {
			t.Fatal("malformed request accepted")
		}
	}
}
