package agentd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestStartProcessConnectsClientOverStdio(t *testing.T) {
	if os.Getenv("GO_WANT_AGENTD_HELPER") == "1" {
		TestAgentdHelperProcess(t)
		return
	}
	process, err := StartProcess(context.Background(), os.Args[0], []string{"-test.run=TestStartProcessConnectsClientOverStdio", "--", "app-server"}, []string{"GO_WANT_AGENTD_HELPER=1"})
	if err != nil {
		t.Fatalf("StartProcess() error = %v", err)
	}
	t.Cleanup(func() { _ = process.Close() })
	if err := process.Client.Initialize(context.Background()); err != nil {
		t.Fatalf("Client.Initialize() error = %v", err)
	}
}

func TestStartIsolatedProcessDoesNotInheritSecrets(t *testing.T) {
	t.Setenv("AGENTD_TEST_PARENT_SECRET", "must-not-reach-child")
	process, err := StartIsolatedProcess(context.Background(), os.Args[0], []string{"-test.run=TestStartProcessConnectsClientOverStdio", "--", "app-server"}, []string{"GO_WANT_AGENTD_HELPER=1"})
	if err != nil {
		t.Fatalf("StartIsolatedProcess() error = %v", err)
	}
	t.Cleanup(func() { _ = process.Close() })
	if err := process.Client.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
}

func TestAgentdHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_AGENTD_HELPER") != "1" {
		return
	}
	if os.Getenv("AGENTD_TEST_PARENT_SECRET") != "" {
		fmt.Fprintln(os.Stdout, "parent secret was inherited")
		os.Exit(2)
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, `"method":"initialize"`) {
			fmt.Fprintln(os.Stdout, `{"id":1,"result":{}}`)
			continue
		}
		if strings.Contains(line, `"method":"initialized"`) {
			return
		}
	}
	os.Exit(1)
}

// A child that writes its final response and exits immediately must not lose
// that response: the reaper goroutine may observe the exit before the client
// has read the buffered stdout line.
func TestProcessDeliversResponseWrittenBeforeChildExit(t *testing.T) {
	if os.Getenv("GO_WANT_AGENTD_EXIT_HELPER") == "1" {
		scanner := bufio.NewScanner(os.Stdin)
		if scanner.Scan() {
			fmt.Fprintln(os.Stdout, `{"id":1,"result":{"ok":true}}`)
		}
		return
	}
	process, err := StartProcess(context.Background(), os.Args[0], []string{"-test.run=TestProcessDeliversResponseWrittenBeforeChildExit", "--", "app-server"}, []string{"GO_WANT_AGENTD_EXIT_HELPER=1"})
	if err != nil {
		t.Fatalf("StartProcess() error = %v", err)
	}
	t.Cleanup(func() { _ = process.Close() })
	if err := process.Client.write(map[string]any{"id": 1, "method": "ping", "params": map[string]any{}}); err != nil {
		t.Fatalf("write request: %v", err)
	}
	select {
	case <-process.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("child did not exit")
	}
	if !process.Client.reader.Scan() {
		t.Fatalf("response written before child exit was lost: %v", process.Client.reader.Err())
	}
	if got := process.Client.reader.Text(); got != `{"id":1,"result":{"ok":true}}` {
		t.Fatalf("response = %q", got)
	}
}

// startDescendantHelper starts the test binary as a parent that spawns a
// grandchild inheriting stdout and outliving it. role is "hang" (parent blocks
// after signalling readiness) or "exit" (parent answers one request, then exits
// while the grandchild keeps stdout open).
func startDescendantHelper(t *testing.T, ctx context.Context, role string) (*Process, string) {
	t.Helper()
	ready := t.TempDir() + "/ready"
	process, err := StartProcess(ctx, os.Args[0], []string{"-test.run=^TestDescendantHelperProcess$"}, []string{"AGENTD_DESCENDANT_ROLE=" + role, "AGENTD_DESCENDANT_READY=" + ready})
	if err != nil {
		t.Fatalf("StartProcess() error = %v", err)
	}
	t.Cleanup(func() { _ = process.Close() })
	return process, ready
}

func TestDescendantHelperProcess(t *testing.T) {
	role := os.Getenv("AGENTD_DESCENDANT_ROLE")
	switch role {
	case "":
		return
	case "grandchild":
		time.Sleep(4 * time.Second)
		os.Exit(0)
	}
	grandchild := exec.Command(os.Args[0], "-test.run=^TestDescendantHelperProcess$")
	grandchild.Env = []string{"AGENTD_DESCENDANT_ROLE=grandchild"}
	grandchild.Stdout = os.Stdout
	if err := grandchild.Start(); err != nil {
		os.Exit(2)
	}
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		os.Exit(3)
	}
	if role == "exit" {
		fmt.Fprintln(os.Stdout, `{"id":1,"result":{"ok":true}}`)
		os.Exit(0)
	}
	_ = os.WriteFile(os.Getenv("AGENTD_DESCENDANT_READY"), []byte("ready"), 0600)
	select {}
}

// Cancelling a pending read must not wait for a descendant that inherited
// stdout and outlives the killed child.
func TestProcessCancellationUnblocksReadHeldByDescendant(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	process, ready := startDescendantHelper(t, ctx, "hang")
	result := make(chan error, 1)
	go func() {
		_, err := process.Client.call(ctx, "ping", map[string]any{})
		result <- err
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper never received the request")
		}
		time.Sleep(5 * time.Millisecond)
	}
	started := time.Now()
	cancel()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("call() succeeded after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("read still blocked %s after cancellation because a descendant holds stdout", time.Since(started))
	}
	select {
	case <-process.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("child was not reaped after cancellation")
	}
}

// After a normal exit the buffered response stays readable even though a
// descendant keeps stdout open, and the read side is then released instead of
// blocking until the descendant exits.
func TestProcessReleasesStdoutAfterExitWhenDescendantHoldsIt(t *testing.T) {
	previous := stdoutDrainGrace
	// Long enough for a busy machine to move the response out of the pipe, and
	// well below the 4 s that the descendant lives.
	stdoutDrainGrace = time.Second
	t.Cleanup(func() { stdoutDrainGrace = previous })
	process, _ := startDescendantHelper(t, context.Background(), "exit")
	if err := process.Client.write(map[string]any{"id": 1, "method": "ping", "params": map[string]any{}}); err != nil {
		t.Fatalf("write request: %v", err)
	}
	<-process.Done()
	if !process.Client.reader.Scan() || process.Client.reader.Text() != `{"id":1,"result":{"ok":true}}` {
		t.Fatalf("response written before exit was lost: %v", process.Client.reader.Err())
	}
	for process.Client.reader.Scan() {
	}
	// Had the read waited for the descendant, it would have ended with EOF.
	if err := process.Client.reader.Err(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stdout ended with %v after exit, want it released while a descendant holds it", err)
	}
}

func TestProcessCloseStopsChild(t *testing.T) {
	if os.Getenv("GO_WANT_AGENTD_SLEEP_HELPER") == "1" {
		select {}
	}
	process, err := StartProcess(context.Background(), os.Args[0], []string{"-test.run=TestProcessCloseStopsChild", "--", "app-server"}, []string{"GO_WANT_AGENTD_SLEEP_HELPER=1"})
	if err != nil {
		t.Fatalf("StartProcess() error = %v", err)
	}
	if err := process.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	select {
	case <-process.Done():
	case <-time.After(time.Second):
		t.Fatal("child did not exit after Close")
	}
}

func TestStartCodexAppServerUsesStdioProtocol(t *testing.T) {
	if os.Getenv("GO_WANT_AGENTD_HELPER") == "1" {
		TestAgentdHelperProcess(t)
		return
	}
	workspace := t.TempDir()
	process, err := StartCodexAppServer(context.Background(), os.Args[0], []string{"GO_WANT_AGENTD_HELPER=1", "CODEX_HOME=test-attempt-home", "CODEX_WORKSPACE=" + workspace})
	if err != nil {
		t.Fatalf("StartCodexAppServer() error = %v", err)
	}
	t.Cleanup(func() { _ = process.Close() })
	if process.cmd.Dir != workspace {
		t.Fatalf("App Server working directory = %q, want %q", process.cmd.Dir, workspace)
	}
	if err := process.Client.Initialize(context.Background()); err != nil {
		t.Fatalf("Client.Initialize() error = %v", err)
	}
}

func TestStartCodexAppServerRequiresExplicitCodexHome(t *testing.T) {
	_, err := StartCodexAppServer(context.Background(), os.Args[0], nil)
	if err == nil || !strings.Contains(err.Error(), "CODEX_HOME") {
		t.Fatalf("StartCodexAppServer() error = %v, want explicit CODEX_HOME rejection", err)
	}
}

func TestRealCodexAppServerInitializesWhenExplicitlyEnabled(t *testing.T) {
	if os.Getenv("CODEX_AGENTD_REAL") != "1" {
		t.Skip("set CODEX_AGENTD_REAL=1 to probe the installed Codex App Server")
	}
	executable := os.Getenv("CODEX_AGENTD_BINARY")
	if executable == "" {
		t.Fatal("CODEX_AGENTD_BINARY is required when real probe is enabled")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	process, err := StartCodexAppServer(ctx, executable, []string{"CODEX_HOME=C:\\Users\\test\\Documents\\Codex\\2026-09-19\\g\\work\\agentd-real-codex-home"})
	if err != nil {
		t.Fatalf("StartCodexAppServer() error = %v", err)
	}
	defer func() { _ = process.Close() }()
	if err := process.Client.Initialize(ctx); err != nil {
		t.Fatalf("real Client.Initialize() error = %v", err)
	}
}
