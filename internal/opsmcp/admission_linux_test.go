//go:build linux

package opsmcp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

type admissionProcessPlatform struct {
	*fakeProxmox
	effects string
}

func (p admissionProcessPlatform) CreateGuest(ctx context.Context, r CreateWorkerRequest, id int) (ProxmoxGuest, error) {
	f, err := os.OpenFile(p.effects, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return ProxmoxGuest{}, err
	}
	_, err = f.WriteString("create\n")
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return ProxmoxGuest{}, ErrOutcomeUncertain
	}
	return p.fakeProxmox.CreateGuest(ctx, r, id)
}

func TestAdmissionProcessClient(t *testing.T) {
	t.Parallel()
	path := os.Getenv("W7_SYNTHETIC_JOURNAL")
	if path == "" {
		return
	}
	if _, err := os.Stdout.WriteString("ready\n"); err != nil {
		t.Fatal(err)
	}
	var release [1]byte
	if _, err := io.ReadFull(os.Stdin, release[:]); err != nil {
		t.Fatal(err)
	}
	p := admissionProcessPlatform{newFakeProxmox(), os.Getenv("W7_SYNTHETIC_EFFECTS")}
	cfg := Config{WorkerHosts: map[int]WorkerHost{3000: x2Host("worker-1")}, SSHHosts: []string{"worker-1"}, StatePath: path, ClientGeneration: 1, Limits: Limits{MaxWorkers: 2, MaxLarge: 1}, Pool: PoolCodexWorkers}
	s := NewServer(p, nil, cfg, NullAudit())
	_, err := s.CreateWorker(context.Background(), CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionTwoProcessesShareOneEffect(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	effects := filepath.Join(t.TempDir(), "effects")
	var children []*exec.Cmd
	var outputs []*bytes.Buffer
	var inputs []io.WriteCloser
	var ready []*bufio.Reader
	for i := 0; i < 2; i++ {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAdmissionProcessClient$")
		cmd.Env = append(os.Environ(), "W7_SYNTHETIC_JOURNAL="+cfg.StatePath, "W7_SYNTHETIC_EFFECTS="+effects)
		out := &bytes.Buffer{}
		cmd.Stderr = out
		input, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		output, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children, outputs = append(children, cmd), append(outputs, out)
		inputs, ready = append(inputs, input), append(ready, bufio.NewReader(output))
	}
	// Both real processes have reached the barrier before either can acquire
	// the journal lock. No sleep or inferred scheduling delay supplies evidence.
	for _, reader := range ready {
		line, err := reader.ReadString('\n')
		if err != nil || line != "ready\n" {
			t.Fatal("client did not reach barrier", err)
		}
	}
	for _, input := range inputs {
		if _, err := input.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		if err := input.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for i, cmd := range children {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("client failed: %v %s", err, outputs[i].String())
		}
	}
	if got := string(recoveryRead(t, effects)); got != "create\n" {
		t.Fatal("cross-process replay", got)
	}
}

type admissionAuditProbe struct {
	t    *testing.T
	lock string
}

func (p admissionAuditProbe) Write(b []byte) (int, error) {
	// Deterministically observe kernel lock ownership at the audit boundary,
	// without sleep-based inference or scheduling a competing mutation.
	f, err := os.OpenFile(p.lock, os.O_RDWR, 0)
	if err != nil {
		p.t.Fatal(err)
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		p.t.Fatal("audit escaped the admission flock", err)
	}
	return len(b), nil
}

func TestAdmissionToolAuditRemainsUnderFlock(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	s := NewServer(newFakeProxmox(), nil, cfg, NewAuditLogger(admissionAuditProbe{t, cfg.StatePath + ".lock"}))
	if _, err := s.CallTool(context.Background(), "list_workers", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RefuseToolCall(); !errors.Is(err, ErrInvalidArguments) {
		t.Fatal(err)
	}
	if strings.Contains((&AdmissionError{Reason: "synthetic-private-value"}).Error(), "synthetic-private-value") {
		t.Fatal("unrecognized admission reason exposed caller data")
	}
}
