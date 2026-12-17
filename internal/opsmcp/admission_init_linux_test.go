//go:build linux

package opsmcp

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestX2InitializationDirectoryOwnership(t *testing.T) {
	t.Parallel()
	st := syscall.Stat_t{Mode: syscall.S_IFDIR | 0700, Uid: uint32(os.Geteuid())}
	if !initializationDirectoryStat(st) {
		t.Fatal("service-owned private directory refused")
	}
	st.Uid++
	if initializationDirectoryStat(st) {
		t.Fatal("foreign-owned private directory admitted")
	}
	st.Uid = 0
	if os.Geteuid() != 0 && initializationDirectoryStat(st) {
		t.Fatal("root ownership substituted for service ownership")
	}
}

func TestX2InitializationPinsDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "ops")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f, pinned, err := openInitializationDirectory(filepath.Join(dir, "journal.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	moved := filepath.Join(root, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if err := os.Symlink(other, dir); err != nil {
		t.Fatal(err)
	}
	// All later bootstrap IO addresses the already opened directory, never the
	// replacement symlink or its target.
	if err := os.WriteFile(pinned, []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(moved, "journal.json")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(other)
	if err != nil || len(entries) != 0 {
		t.Fatal("bootstrap followed replacement directory", err)
	}
}
