//go:build linux

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/execenv"
)

// All real process-global subreaper tests run in an isolated test executable.
// Environment switches exist only in this _test.go file, never production.
func TestRealOrphanedSetsidDescendant(t *testing.T) {
	switch os.Getenv("HWT_TEST_PROCESS") {
	case "detached":
		gate := os.NewFile(3, "gate")
		ready := os.NewFile(4, "ready")
		_, err := ready.Write([]byte{1})
		must(t, err)
		ready.Close()
		var b [1]byte
		_, err = gate.Read(b[:])
		if err != io.EOF {
			t.Fatal("gate did not close")
		}
		gate.Close()
		// This descendant created a new session and survived the direct child.
		time.Sleep(10 * time.Millisecond)
		return
	case "direct":
		binary, err := os.Executable()
		must(t, err)
		cmd := exec.Command(binary, "-test.run=^TestRealOrphanedSetsidDescendant$")
		cmd.Env = append(os.Environ(), "HWT_TEST_PROCESS=detached")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.ExtraFiles = []*os.File{os.NewFile(3, "gate"), os.NewFile(4, "ready")}
		must(t, cmd.Start())
		// Deliberately exit without waiting. The subreaper must adopt it.
		return
	case "tool":
		cfg, d, _, _ := fixture(t)
		cfg.reapTimeout = 40 * time.Millisecond
		d.subreaper = setSubreaper
		d.wait = waitChild
		dir := os.Getenv("HWT_TEST_TREE")
		d.openRoot = func(uid uint32) (*execenv.Tree, error) {
			root, err := os.Open(dir)
			if err != nil {
				return nil, err
			}
			return execenv.NewTree(root, uid)
		}
		gateR := os.NewFile(3, "gate")
		readyW := os.NewFile(4, "ready")
		readyR := os.NewFile(5, "ready-reader")
		d.prepare = func() error {
			binary, err := os.Executable()
			if err != nil {
				return err
			}
			cmd := exec.Command(binary, "-test.run=^TestRealOrphanedSetsidDescendant$")
			cmd.Env = append(os.Environ(), "HWT_TEST_PROCESS=direct")
			cmd.ExtraFiles = []*os.File{gateR, readyW}
			if err := cmd.Run(); err != nil {
				return err
			}
			gateR.Close()
			readyW.Close()
			var ready [1]byte
			_, err = io.ReadFull(readyR, ready[:])
			return err
		}
		code, out := call(cfg, d, []string{"install", "host-key-pub"}, frame("host-key-pub", payload("host-key-pub")))
		if code == 0 || out != "not-exhausted\n" {
			t.Fatalf("live detached descendant: %d %q", code, out)
		}
		fmt.Print(out)
		return
	case "supervisor":
		// The isolated outer process adopts any descendant surviving the tool's
		// actual exit, so the test can release and reap it without leaking it.
		must(t, setSubreaper())
		cfg, d, dir, _ := fixture(t)
		d.wait = waitChild
		gateR, gateW, err := os.Pipe()
		must(t, err)
		defer gateR.Close()
		defer gateW.Close()
		readyR, readyW, err := os.Pipe()
		must(t, err)
		defer readyR.Close()
		defer readyW.Close()
		binary, err := os.Executable()
		must(t, err)
		cmd := exec.Command(binary, "-test.run=^TestRealOrphanedSetsidDescendant$")
		cmd.Env = append(os.Environ(), "HWT_TEST_PROCESS=tool", "HWT_TEST_TREE="+dir)
		cmd.ExtraFiles = []*os.File{gateR, readyW, readyR}
		output, err := cmd.CombinedOutput()
		must(t, err)
		if string(output) != "not-exhausted\nPASS\n" {
			t.Fatalf("tool result: %q", output)
		}
		// The tool process has exited. Acquiring its released lock cannot
		// change not-exhausted into a successful completion receipt.
		tree, err := d.openRoot(cfg.ownerUID)
		must(t, err)
		lock, err := tree.Lock(cfg.lockPath, cfg.ownerUID, cfg.ownerGID, false)
		must(t, err)
		must(t, lock.Close())
		must(t, tree.Close())
		if strings.Contains(string(output), "ok ") || !bytes.HasPrefix(output, []byte("not-exhausted\n")) {
			t.Fatal("lock changed result")
		}
		_, err = os.Stat(filepath.Join(dir, cfg.paths[1]))
		must(t, err)
		// Release and actually reap the orphan. No process is left behind.
		must(t, gateW.Close())
		if !exhaustChildren(d, 5*time.Second) {
			t.Fatal("released descendant was not reaped")
		}
		return
	}
	binary, err := os.Executable()
	must(t, err)
	cmd := exec.Command(binary, "-test.run=^TestRealOrphanedSetsidDescendant$")
	cmd.Env = append(os.Environ(), "HWT_TEST_PROCESS=supervisor")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolated orphan test failed: %s", output)
	}
}

func TestBuiltArgumentBoundary(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "worker-tools")
	build := exec.Command("go", "build", "-o", binary, ".")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	output, err := build.CombinedOutput()
	if err != nil {
		t.Fatalf("build: %s", output)
	}
	for _, args := range [][]string{{"unknown"}, {"exec", "extra"}, {"install", "/tmp/host-key"}, {""}} {
		cmd := exec.Command(binary, args...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "INHERITED_SYNTHETIC=" + secretMarker, "HOMELAB_WORKER_TOOLS_DEST=/synthetic-wrong"}
		output, err := cmd.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 2 || !bytes.Equal(output, []byte("refused arguments\n")) || strings.Contains(string(output), secretMarker) {
			t.Fatal("built classification differs")
		}
	}
}
