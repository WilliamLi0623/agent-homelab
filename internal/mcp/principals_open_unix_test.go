//go:build unix

package mcp

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// loadWithin runs LoadPrincipalsFile in a goroutine and fails the test if it
// does not return in time. release unblocks a loader stuck opening a FIFO so the
// goroutine does not outlive the test.
func loadWithin(t *testing.T, path string, release func()) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := LoadPrincipalsFile(path, testDefaultToken, newTestServerNames())
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		release()
		<-done
		t.Fatalf("LoadPrincipalsFile(%s) blocked instead of refusing", filepath.Base(path))
		return nil
	}
}

func makeFIFO(t *testing.T, dir string) (path string, release func()) {
	t.Helper()
	path = filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	return path, func() {
		// Opening the other end read-write completes a blocked open.
		if f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	}
}

func TestLoadPrincipalsFileRefusesFIFOWithoutBlocking(t *testing.T) {
	path, release := makeFIFO(t, t.TempDir())
	if err := loadWithin(t, path, release); err == nil {
		t.Fatal("FIFO accepted")
	}
}

func TestLoadPrincipalsFileRefusesSymlinkToFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	target, release := makeFIFO(t, dir)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := loadWithin(t, link, release); err == nil {
		t.Fatal("symlink to FIFO accepted")
	}
}

func TestLoadPrincipalsFileRefusesDeviceWithoutBlocking(t *testing.T) {
	for _, device := range []string{"/dev/null", "/dev/zero"} {
		if _, err := os.Stat(device); err != nil {
			continue
		}
		if err := loadWithin(t, device, func() {}); err == nil {
			t.Fatalf("%s accepted", device)
		}
	}
}

// Decision: the final path component must not be a symlink. A credential file is
// referenced by its real path; a link could be repointed by whoever owns the
// directory, and the mode check would then apply to a file nobody reviewed.
func TestLoadPrincipalsFileRefusesSymlinkToRegularFile(t *testing.T) {
	body := `[{"name":"hermes","token_sha256":"` + hashOf("t") + `","tools":["get_task"]}]`
	target := writePrincipalsFile(t, 0o600, body)
	link := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPrincipalsFile(target, testDefaultToken, newTestServerNames()); err != nil {
		t.Fatalf("control: real path refused: %v", err)
	}
	if _, err := LoadPrincipalsFile(link, testDefaultToken, newTestServerNames()); err == nil {
		t.Fatal("symlink to regular file accepted")
	}
}
