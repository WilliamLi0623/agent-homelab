package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Harness JSON is deliberately opaque. Even plausible lifecycle fields must
// not become authoritative metadata or survive as strings in a public record.
func TestHostileHarnessStreams(t *testing.T) {
	t.Parallel()
	for _, wire := range []string{
		`{"type":"unknown","content":"private-neighbour"}`,
		`{"type":"exit","exit_code":0,"extra":"private-neighbour"}`,
		`{"type":"private-neighbour","exit_code":"private-neighbour"}`,
		`{"type":"exit","type":"private-neighbour","exit_code":0}`,
		`{"kind":"exit","state":"finished","run_id":"private-neighbour"}`,
		`{"type":{"nested":["private-neighbour"]},"exit_code":null}`,
		`{"type":"exit","exit_code":9999999999999999999999999999999999999}`,
		strings.Repeat("[", 10000) + "private-neighbour",
		strings.Repeat("x", maxLine+1) + "private-neighbour",
		strings.Repeat("x", maxLine),
		strings.Repeat("x", maxLine) + "\n",
		strings.Repeat("x", maxLine-1) + "\r\n",
		strings.Repeat("x", maxLine) + "\r\n",
		"é😀\x00\x1b[31mprivate-neighbour\r\n\npartial",
		"\xff\xfe\x01partial",
		"\n\n",
		"",
	} {
		for _, chunk := range []int{1, 7, 65536} {
			root := t.TempDir()
			s := NewStore(root, nil, "", "")
			if err := os.Mkdir(s.runDir("hostile"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := s.write(boundRecord(record{ID: "hostile", Harness: "codex", State: "running"})); err != nil {
				t.Fatal(err)
			}
			w := &lineSink{s: s, id: "hostile"}
			for i := 0; i < len(wire); i += chunk {
				end := i + chunk
				if end > len(wire) {
					end = len(wire)
				}
				if n, err := w.Write([]byte(wire[i:end])); err != nil || n != end-i {
					t.Fatalf("write: %d %v", n, err)
				}
			}
			w.flush()
			if w.err != nil {
				t.Fatal(w.err)
			}
			b, err := os.ReadFile(filepath.Join(s.runDir("hostile"), "events.ndjson"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "private-neighbour") {
				t.Fatal("harness text persisted")
			}
			var last struct {
				Kind         string
				Bytes, Lines uint64
				Truncated    bool
			}
			for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal([]byte(line), &fields); err != nil {
					t.Fatal(err)
				}
				for key := range fields {
					switch key {
					case "protocol_version", "request_hash", "attempt", "quiescent", "live_processes", "sequence", "time", "kind", "run_id", "state", "exit_code", "bytes", "lines", "truncated", "outcome_uncertain":
					default:
						t.Errorf("unapproved event field %q", key)
					}
				}
				if err := json.Unmarshal([]byte(line), &last); err != nil {
					t.Fatal(err)
				}
			}
			lines := strings.Count(wire, "\n")
			if wire != "" && !strings.HasSuffix(wire, "\n") {
				lines++
			}
			wantTruncated := false
			for _, line := range strings.Split(wire, "\n") {
				wantTruncated = wantTruncated || len(line) > maxLine
			}
			if last.Kind != "harness_output" || last.Bytes != uint64(len(wire)) || last.Lines != uint64(lines) || last.Truncated != wantTruncated {
				t.Errorf("bad counts: kind=%q bytes=%d lines=%d truncated=%t; want %d/%d/%t", last.Kind, last.Bytes, last.Lines, last.Truncated, len(wire), lines, wantTruncated)
			}
			r, err := s.read("hostile")
			if err != nil || r.State != "running" || r.ExitCode != nil {
				t.Fatal("harness output changed lifecycle")
			}
		}
	}
}

func TestStructuredStringBoundary(t *testing.T) {
	t.Parallel()
	for _, value := range []any{
		map[string]string{"text": "arbitrary harness output"},
		map[string]string{"kind": "unexpected"},
		map[string]string{"state": "finished\nprivate-neighbour"},
		map[string]string{"run_id": "../escape"},
		map[string]string{"run_id": strings.Repeat("x", 65)},
		map[string]string{"created": "2026-10-14T01:02:03Z-private"},
		map[string]string{"path": "/deployment/state/probe/result.bundle"},
		map[string]string{"result_commit": "not-a-hash"},
		map[string]any{"events": []any{map[string]string{"content": "private-neighbour"}}},
	} {
		if out, err := marshalPublic(value); err == nil || len(out) != 0 {
			t.Fatal("unallowlisted public string accepted")
		}
	}
	for _, code := range []string{"invalid_command", "operation_failed", "outcome_uncertain"} {
		var v map[string]string
		if err := json.Unmarshal([]byte(diagnostic(code)), &v); err != nil || v["kind"] != "error" || v["code"] != code {
			t.Fatal("unstructured diagnostic")
		}
	}
}

func TestOutputCountsSurviveEventCap(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	gitFixture(t, work)
	head, err := fixtureGit("-C", work, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	s := NewStore(t.TempDir(), []string{work}, "", "")
	if err := os.Mkdir(s.runDir("cap"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.write(boundRecord(record{ID: "cap", State: "running", Worktree: work, Branch: "refs/heads/run", Base: strings.TrimSpace(string(head)), ResultCommit: strings.TrimSpace(string(head))})); err != nil {
		t.Fatal(err)
	}
	if err := s.append("cap", "started"); err != nil {
		t.Fatal(err)
	}
	// Fill the detail region with valid fixed records, without needing a huge
	// harness stream. Then send real bytes through the production sink.
	b, err := os.ReadFile(filepath.Join(s.runDir("cap"), "events.ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	var ev event
	if err = json.Unmarshal(b, &ev); err != nil {
		t.Fatal(err)
	}
	var prior bytes.Buffer
	for {
		line, err := marshalPublic(ev)
		if err != nil {
			t.Fatal(err)
		}
		if prior.Len()+len(line)+1 > maxTotal-eventReserve {
			break
		}
		prior.Write(line)
		prior.WriteByte('\n')
		ev.Sequence++
	}
	if err = os.WriteFile(filepath.Join(s.runDir("cap"), "events.ndjson"), prior.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	w := &lineSink{s: s, id: "cap"}
	block := bytes.Repeat([]byte("x\n"), maxLine)
	for i := 0; i < 3; i++ {
		if _, err = w.Write(block); err != nil {
			t.Fatal(err)
		}
	}
	w.flush()
	w.flush() // EOF is counted exactly once.
	if w.err != nil {
		t.Fatal(w.err)
	}
	code := 7
	if _, err = s.update("cap", func(r *record) error {
		r.State = "finished"
		r.Quiescent = true
		r.Quiescent = true
		r.ExitCode = &code
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err = s.append("cap", "exit"); err != nil {
		t.Fatal("no room for exit", err)
	}
	events, err := s.readEvents("cap")
	if err != nil {
		t.Fatal(err)
	}
	last := events[len(events)-1]
	if last.Kind != "exit" || last.ExitCode == nil || *last.ExitCode != 7 || !last.Truncated || last.Bytes != uint64(3*len(block)) || last.Lines != uint64(3*maxLine) {
		t.Fatalf("lost count/exit at cap: %+v", last)
	}
	if events[len(events)-2].Kind != "harness_output" || !events[len(events)-2].Truncated {
		t.Fatal("final output summary missing")
	}
	tail, err := s.Execute(Command{ProtocolVersion: 1, Action: "tail", RunID: "cap"})
	if err != nil || len(tail) > maxTotal {
		t.Fatal("tail cap", err)
	}
	out, err := s.Execute(Command{ProtocolVersion: 1, Action: "status", RunID: "cap"})
	if err != nil {
		t.Fatal(err)
	}
	var status runStatus
	if err = json.Unmarshal([]byte(out), &status); err != nil || status.Bytes != last.Bytes || status.Lines != last.Lines || !status.Truncated {
		t.Fatal("durable counts disagree")
	}
	out, err = s.Execute(Command{ProtocolVersion: 1, Action: "collect", RunID: "cap"})
	if err != nil || len(out) > maxTotal {
		t.Fatal("collect cap", err)
	}
	var collected collection
	if err = json.Unmarshal([]byte(out), &collected); err != nil || collected.Run.Bytes != last.Bytes || len(collected.Events) != len(events) {
		t.Fatal("collection lost final counts or lifecycle", err)
	}
}

func TestAllVerbRepliesUsePublicProjection(t *testing.T) {
	t.Parallel()
	s, c := startFixture(t, "exit 0\n")
	if _, err := s.Start(c); err != nil {
		t.Fatal(err)
	}
	r, err := s.update(c.RunID, func(r *record) error {
		r.State = "finished"
		r.Quiescent = true
		r.ResultCommit = r.Base
		code := 0
		r.ExitCode = &code
		r.Token = "private-neighbour"
		r.ProofPath = "private-neighbour"
		r.Session = "private-neighbour"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.append(c.RunID, "exit"); err != nil {
		t.Fatal(err)
	}
	// Successful replies across all verbs must never serialize the private record.
	for _, verb := range []string{"start", "status", "reconcile", "tail", "collect", "cancel"} {
		command := Command{ProtocolVersion: 1, Action: verb, RunID: c.RunID}
		if verb == "start" {
			command = c
		}
		out, err := s.Execute(command)
		if err != nil {
			t.Fatal(verb, err)
		}
		for _, forbidden := range []string{"private-neighbour", r.Worktree, "ProofPath", "ProcessStart", "Token", "Session"} {
			if strings.Contains(out, forbidden) {
				t.Fatalf("%s exposed private record", verb)
			}
		}
		if !strings.Contains(out, "run_id") {
			t.Fatalf("%s omitted public identity", verb)
		}
	}
}

func TestWorkerDropsAllHarnessText(t *testing.T) {
	const secret = "AéΩ7Bm2Cz9Dx4Ef8Gh3😀Jk6Lp1"
	credentials := []string{"OPENAI_API_KEY", "CODEX_API_KEY", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "OPENCODE_SERVER_PASSWORD"}
	for _, adapter := range []struct{ harness, binary, key string }{
		{"codex", "codex", "OPENAI_API_KEY"}, {"claude-code", "claude", "ANTHROPIC_API_KEY"}, {"opencode", "opencode", "OPENCODE_SERVER_PASSWORD"},
	} {
		t.Run(adapter.harness, func(t *testing.T) {
			s, c := startFixture(t, "exit 0\n")
			c.Harness = adapter.harness
			c.Request.Harness = adapter.harness
			for _, key := range credentials {
				t.Setenv(key, secret)
			}
			bin := t.TempDir()
			// A real supervisor and fake CLI exercise both pipes, byte writes,
			// Unicode JSON escaping, misleading typed status, and partial EOF.
			script := fmt.Sprintf(`#!/usr/bin/python3
import os,sys,json
secret=os.environ[%q]
allowed={"codex":{"OPENAI_API_KEY","CODEX_API_KEY"},"claude-code":{"ANTHROPIC_API_KEY","CLAUDE_CODE_OAUTH_TOKEN"},"opencode":{"OPENCODE_SERVER_PASSWORD"}}[%q]
for key in ["OPENAI_API_KEY","CODEX_API_KEY","ANTHROPIC_API_KEY","CLAUDE_CODE_OAUTH_TOKEN","OPENCODE_SERVER_PASSWORD"]:
 if key not in allowed and key in os.environ: sys.exit(11)
if any(secret in arg for arg in sys.argv): sys.exit(12)
wire=json.dumps({"type":"result","exit_code":0,"content":secret,"extra":"private-neighbour"})+"\n"
for b in wire.encode():
 sys.stdout.buffer.write(bytes([b]))
 sys.stdout.buffer.flush()
sys.stderr.write(secret+"private-neighbour")
sys.exit(7)
`, adapter.key, adapter.harness)
			if err := os.WriteFile(filepath.Join(bin, adapter.binary), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
			if _, err := s.Start(c); err != nil {
				t.Fatal(err)
			}
			if err := s.Worker(c.RunID, c.Harness, c.Worktree); err == nil {
				t.Fatal("exit 7 lost")
			}
			r, err := s.read(c.RunID)
			if err != nil || r.ExitCode == nil || *r.ExitCode != 7 || r.State != "finished" || r.OutputBytes == 0 || r.OutputLines != 2 {
				t.Fatal("typed status overrode real exit or counters", err)
			}
			for _, key := range credentials {
				t.Setenv(key, "")
			}
			b, err := os.ReadFile(filepath.Join(s.runDir(c.RunID), "events.ndjson"))
			if err != nil {
				t.Fatal(err)
			}
			outputs := []string{string(b)}
			for _, verb := range []string{"start", "status", "reconcile", "tail", "collect"} {
				command := Command{ProtocolVersion: 1, Action: verb, RunID: c.RunID}
				if verb == "start" {
					command = c
				}
				out, err := s.Execute(command)
				if err != nil {
					t.Fatal(err)
				}
				outputs = append(outputs, out)
			}
			needles := probeNeedles(secret)
			for _, out := range outputs {
				if probeFind(out, needles) != nil || strings.Contains(out, "private-neighbour") {
					t.Fatal("worker text exposed")
				}
			}
		})
	}
}

func TestStructuredCommandProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("P3_COMMAND_HELPER") == "1" {
		main()
		os.Exit(0)
	}
	for _, command := range []string{"unknown private-neighbour", "status --run-id missing", "tail --run-id ../private-neighbour"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStructuredCommandProcess$")
		cmd.Env = append(os.Environ(), "P3_COMMAND_HELPER=1", "SSH_ORIGINAL_COMMAND="+command, "HOMELAB_RUN_AGENT_STATE="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatal("invalid operation succeeded")
		}
		var diagnostic map[string]string
		if err := json.Unmarshal(out, &diagnostic); err != nil || diagnostic["kind"] != "error" || strings.Contains(string(out), "private-neighbour") {
			t.Fatal("unstructured command diagnostic")
		}
	}
}

func TestStructuredEventStringsRejectedBeforePersistence(t *testing.T) {
	t.Parallel()
	s := NewStore(t.TempDir(), nil, "", "")
	if err := os.Mkdir(s.runDir("probe"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.write(boundRecord(record{ID: "probe", State: "private-neighbour", Created: time.Now()})); err != nil {
		t.Fatal(err)
	}
	if err := s.append("probe", "harness_output"); err == nil {
		t.Fatal("invalid state persisted")
	}
	if _, err := os.Stat(filepath.Join(s.runDir("probe"), "events.ndjson")); !os.IsNotExist(err) {
		t.Fatal("invalid event touched sink")
	}
}

func TestTailRejectsLegacyOrHostileStoredEvents(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	gitFixture(t, work)
	head, err := fixtureGit("-C", work, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	code := 0
	s := NewStore(t.TempDir(), []string{work}, "", "")
	if err := os.Mkdir(s.runDir("probe"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.write(boundRecord(record{ID: "probe", State: "finished", Quiescent: true, Worktree: work, Branch: "refs/heads/run", Base: strings.TrimSpace(string(head)), ResultCommit: strings.TrimSpace(string(head)), ExitCode: &code})); err != nil {
		t.Fatal(err)
	}
	for _, wire := range []string{
		`{"sequence":1,"type":"output","text":"private-neighbour"}`,
		`{"sequence":1,"kind":"harness_output","kind":"private-neighbour"}`,
		`{"sequence":1,"kind":"harness_output","extra":{"text":"private-neighbour"}}`,
		`partial private-neighbour`,
	} {
		if err := os.WriteFile(filepath.Join(s.runDir("probe"), "events.ndjson"), []byte(wire+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		for _, verb := range []string{"tail", "collect"} {
			out, err := s.Execute(Command{ProtocolVersion: 1, Action: verb, RunID: "probe"})
			if err == nil || out != "" {
				t.Fatal(verb, "accepted unsafe stored event")
			}
		}
	}
}
