package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
)

func TestW1VM101StartDisabled(t *testing.T) {
	t.Parallel()
	ssh := newFakeSSH()
	cfg := testConfig(t)
	s := NewServer(newFakeProxmox(), ssh, cfg, NullAudit())
	r := StartRunRequest{Budget: testBudget(), Host: cfg.VM101Host, Harness: HarnessCodex, Repo: "/work/example", BaseRef: strings.Repeat("a", 40), ObjectiveFile: "objective.md", CardID: "c1", IdempotencyKey: "c1:attempt:1:start"}
	if _, err := s.StartRun(context.Background(), r); !errors.Is(err, ErrUnsupportedRunContract) {
		t.Fatal("VM101 must remain disabled", err)
	}
	if len(recoveryJournal(t, cfg.StatePath).Operations) != 0 {
		t.Fatal("VM101 wrote intent")
	}
}
func TestW1HostileTerminalEventRejected(t *testing.T) {
	t.Parallel()
	_, r := p3Client(t, "exit 1\n")
	e := P3EventObservation{ProtocolVersion: 1, RequestHash: nativeRequest(r).Hash(), Attempt: 1, Sequence: 1, Time: "2026-10-20T00:00:00Z", Kind: "exit", RunID: runIdentity(r), State: "finished"}
	b, _ := json.Marshal(e)
	if _, err := decodeP3Events(append(b, '\n'), runIdentity(r)); err == nil {
		t.Fatal("terminal event without quiescence accepted")
	}
	e.State = "running"
	e.Kind = "harness_output"
	e.Bytes = math.MaxUint64
	b, _ = json.Marshal(e)
	if _, err := decodeP3Events(append(b, '\n'), runIdentity(r)); err == nil {
		t.Fatal("counter cannot fit MCP schema")
	}
}

func TestW1NativeProjectionPreservesProvenanceAndBounds(t *testing.T) {
	t.Parallel()
	s, r := p3Client(t, "exit 0\n")
	var stream bytes.Buffer
	for i := 1; i <= 250; i++ {
		e := P3EventObservation{ProtocolVersion: 1, RequestHash: nativeRequest(r).Hash(), Attempt: 1, Sequence: uint64(i), Time: "2026-10-20T00:00:00Z", Kind: "harness_output", RunID: runIdentity(r), State: "running", Bytes: uint64(i * 100), Lines: uint64(i)}
		b, _ := json.Marshal(e)
		stream.Write(b)
		stream.WriteByte('\n')
	}
	if err := os.WriteFile(s.config.SSHBinary, []byte("#!/bin/sh\nprintf '%s' "+remoteQuote(stream.String())), 0700); err != nil {
		t.Fatal(err)
	}
	server := NewServer(newFakeProxmox(), s, s.config, NullAudit())
	tail, err := server.TailRun(context.Background(), runIdentity(r), 200)
	if err != nil || !tail.Truncated || len(tail.Events) == 0 || len(tail.Events) > 200 {
		t.Fatal(tail, err)
	}
	last := tail.Events[len(tail.Events)-1]
	if last.Sequence != 250 || last.Attempt != 1 || last.ByteCount != 25000 || last.LineCount != 250 || last.NativeKind != "harness_output" || last.NativeState != "running" || last.RequestHash != nativeRequest(r).Hash() || last.Type != StatusEventProgress || last.Truncated {
		t.Fatal("lost native provenance")
	}
	raw, _ := json.Marshal(tail)
	if len(raw) > 65536 {
		t.Fatal("MCP byte bound exceeded")
	}
	for name, bad := range map[string]string{
		"empty":         "",
		"wrong-hash":    strings.ReplaceAll(stream.String(), nativeRequest(r).Hash(), strings.Repeat("b", 64)),
		"wrong-attempt": strings.ReplaceAll(stream.String(), `"attempt":1`, `"attempt":2`),
		"incompatible":  strings.ReplaceAll(stream.String(), `"protocol_version":1`, `"protocol_version":2`),
		"hostile-text":  strings.ReplaceAll(stream.String(), `"kind":"harness_output"`, `"kind":"synthetic-private-value"`),
		"oversize":      strings.Repeat("x", p3MaxReply+1),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(s.config.SSHBinary, []byte("#!/bin/sh\nprintf '%s' "+remoteQuote(bad)), 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := s.tailRun(context.Background(), runIdentity(r), 20); !errors.Is(err, ErrOutcomeUncertain) {
				t.Fatal("bad native stream accepted", err)
			}
		})
	}
}
