//go:build linux

package sessionadmission

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestInstanceLockLifetimeAndCloseOnExec(t *testing.T) {
	database := filepath.Join(t.TempDir(), "controller.sqlite")
	lock, err := AcquireInstanceLock(database)
	if err != nil {
		t.Fatal(err)
	}
	if lock == nil {
		t.Fatal("missing held lock")
	}
	if _, err := AcquireInstanceLock(database); !errors.Is(err, ErrInstanceBusy) {
		t.Fatalf("second instance: %v", err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestInstanceLockChild$", "-test.v")
	command.Env = append(os.Environ(), "CODEX_TEST_LOCK_DATABASE="+database)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("exec isolation: %v\n%s", err, output)
	}
}

func TestInstanceLockChild(t *testing.T) {
	database := os.Getenv("CODEX_TEST_LOCK_DATABASE")
	if database == "" {
		t.Skip("subprocess helper")
	}
	if os.Getenv("CODEX_TEST_LOCK_MODE") == "exit-holder" {
		if _, err := AcquireInstanceLock(database); err != nil {
			t.Fatal(err)
		}
		return
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(filepath.Dir(database), "controller.lock")
	for _, entry := range entries {
		path, _ := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if path == lockPath {
			t.Fatalf("instance lock descriptor inherited across exec: %s", entry.Name())
		}
	}
	if _, err := AcquireInstanceLock(database); !errors.Is(err, ErrInstanceBusy) {
		t.Fatalf("live parent must exclude child: %v", err)
	}
}

func TestInstanceLockReleasedOnlyByHolderExit(t *testing.T) {
	database := filepath.Join(t.TempDir(), "controller.sqlite")
	command := exec.Command(os.Args[0], "-test.run=^TestInstanceLockChild$", "-test.v")
	command.Env = append(os.Environ(), "CODEX_TEST_LOCK_DATABASE="+database, "CODEX_TEST_LOCK_MODE=exit-holder")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("holder: %v\n%s", err, output)
	}
	if _, err := AcquireInstanceLock(database); err != nil {
		t.Fatalf("exited holder still excludes successor: %v", err)
	}
}

func TestInstanceLockRejectsSymlinkAndNonFile(t *testing.T) {
	for _, kind := range []string{"symlink", "directory"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "controller.lock")
			if kind == "symlink" {
				target := filepath.Join(dir, "target")
				if err := os.WriteFile(target, []byte("retain"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := AcquireInstanceLock(filepath.Join(dir, "controller.sqlite")); err == nil {
				t.Fatal(fmt.Sprintf("accepted %s lock target", kind))
			}
		})
	}
}
