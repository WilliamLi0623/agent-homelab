package muse

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

// runFailingTool runs one terminal call through the Runner and returns the
// result the model receives, after checking that the recorded event matches it.
func runFailingTool(t *testing.T, terminal *Terminal, command string) ToolResult {
	t.Helper()
	client := &scriptedClient{responses: []Response{
		functionCallResponse("resp-1", "call-1", fmt.Sprintf(`{"command":%q}`, command)),
		messageResponse("resp-2", "done"),
	}}
	result, err := NewRunner(client, terminal, "muse-spark-1.3-contributor").Run(context.Background(), "do it")
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 2 || len(client.requests[1].Input) != 1 {
		t.Fatalf("requests = %+v", client.requests)
	}
	output := client.requests[1].Input[0].Output
	recorded := false
	for _, e := range result.Events {
		if e.Method == "muse.tool_result" {
			recorded = string(e.Params) == output
		}
	}
	if !recorded {
		t.Fatalf("muse.tool_result event does not match model output %q", output)
	}
	var forwarded ToolResult
	if err := json.Unmarshal([]byte(output), &forwarded); err != nil {
		t.Fatal(err)
	}
	return forwarded
}

func TestRunnerForwardsFailedCommandOutput(t *testing.T) {
	command := "printf boom; printf broken >&2; exit 3"
	if runtime.GOOS == "windows" {
		command = "[Console]::Out.Write('boom'); [Console]::Error.Write('broken'); exit 3"
	}
	got := runFailingTool(t, NewTerminal(t.TempDir()), command)
	if want := (ToolResult{ExitCode: 3, Stdout: "boom", Stderr: "broken"}); got != want {
		t.Fatalf("tool result = %+v, want %+v", got, want)
	}
}

func TestRunnerBoundsFailedCommandOutput(t *testing.T) {
	command := "printf 1234567890; printf 1234567890 >&2; exit 3"
	if runtime.GOOS == "windows" {
		command = "[Console]::Out.Write('1234567890'); [Console]::Error.Write('1234567890'); exit 3"
	}
	got := runFailingTool(t, NewTerminalWithLimits(t.TempDir(), time.Minute, 8, 1), command)
	if want := (ToolResult{ExitCode: 3, Stdout: "12345678", Stderr: "12345678", Truncated: true}); got != want {
		t.Fatalf("tool result = %+v, want %+v", got, want)
	}
}

func TestRunnerReportsTimeoutWithPartialOutput(t *testing.T) {
	const limit = 128
	timeout := time.Second
	command := "printf before; printf '%0200d' 0 >&2; sleep 30"
	if runtime.GOOS == "windows" {
		timeout = 8 * time.Second // PowerShell startup is slow.
		command = "[Console]::Out.Write('before'); [Console]::Error.Write('0' * 200); Start-Sleep -Seconds 30"
	}
	got := runFailingTool(t, NewTerminalWithLimits(t.TempDir(), timeout, limit, 1), command)
	if got.ExitCode == 0 || got.Stdout != "before" || !got.Truncated {
		t.Fatalf("tool result = %+v", got)
	}
	if !strings.HasPrefix(got.Stderr, "000") || !strings.Contains(got.Stderr, "timed out") || len(got.Stderr) > limit {
		t.Fatalf("stderr (%d bytes) = %q", len(got.Stderr), got.Stderr)
	}
}

func TestRunnerReportsSignalledCommandAsFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX signals only")
	}
	got := runFailingTool(t, NewTerminal(t.TempDir()), "printf before; kill -KILL $$")
	if got.ExitCode == 0 || got.Stdout != "before" || !strings.Contains(got.Stderr, "killed") {
		t.Fatalf("tool result = %+v", got)
	}
}

func TestRunnerReportsRejectedCommandAsFailure(t *testing.T) {
	got := runFailingTool(t, NewTerminal(t.TempDir()), "ssh host true")
	if want := (ToolResult{ExitCode: 1, Stderr: "terminal command rejected: unsafe command"}); got != want {
		t.Fatalf("tool result = %+v, want %+v", got, want)
	}
}
