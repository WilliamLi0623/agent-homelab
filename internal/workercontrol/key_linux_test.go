//go:build linux

package workercontrol

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func writeTestKey(t *testing.T, dir string) (string, []byte) {
	t.Helper()
	_, key := testSigner(t)
	path := filepath.Join(dir, "synthetic-key")
	if err := os.WriteFile(path, key, 0600); err != nil {
		t.Fatal(err)
	}
	return path, key
}

func TestLoadSignerPrivateFileMatchesTrustedConstructor(t *testing.T) {
	path, key := writeTestKey(t, t.TempDir())
	loaded, err := LoadSigner(path, uint32(os.Geteuid()), "key-v1")
	if err != nil {
		t.Fatal(err)
	}
	want, err := NewSigner("key-v1", key)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := loaded.Token(testIdentity())
	b, _ := want.Token(testIdentity())
	if a != b {
		t.Fatal("loader changed key bytes")
	}
	// Signing uses the private in-memory copy, independent of the later file.
	if err := os.WriteFile(path, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	a, _ = loaded.Token(testIdentity())
	if a != b {
		t.Fatal("signer reread a replaced key")
	}
}

func TestLoadSignerRejectsUnsafeFilesAndPathsWithoutLeaking(t *testing.T) {
	for _, kind := range []string{"missing", "mode0400", "mode0640", "mode0644", "mode0666", "setuid", "owner", "hardlink", "symlink", "ancestor-symlink", "fifo", "directory", "short", "oversize", "empty", "relative", "dotdot", "duplicate-slash", "invalid-key-id"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			path, _ := writeTestKey(t, dir)
			uid := uint32(os.Geteuid())
			keyID := "key-v1"
			var changeErr error
			switch kind {
			case "missing":
				path += "-missing-secret-marker"
			case "mode0400":
				changeErr = os.Chmod(path, 0400)
			case "mode0640":
				changeErr = os.Chmod(path, 0640)
			case "mode0644":
				changeErr = os.Chmod(path, 0644)
			case "mode0666":
				changeErr = os.Chmod(path, 0666)
			case "setuid":
				changeErr = os.Chmod(path, 0600|os.ModeSetuid)
			case "owner":
				uid++
			case "hardlink":
				changeErr = os.Link(path, path+"-other")
			case "symlink":
				changeErr = os.Symlink(path, path+"-link")
				path += "-link"
			case "ancestor-symlink":
				changeErr = os.Symlink(dir, filepath.Join(dir, "link"))
				path = filepath.Join(dir, "link", "synthetic-key")
			case "fifo":
				path = filepath.Join(dir, "fifo-secret-marker")
				changeErr = unix.Mkfifo(path, 0600)
			case "directory":
				path = dir
			case "short":
				changeErr = os.WriteFile(path, make([]byte, 31), 0600)
			case "oversize":
				changeErr = os.Truncate(path, 1<<30)
			case "empty":
				changeErr = os.Truncate(path, 0)
			case "relative":
				path = "synthetic-secret-marker"
			case "dotdot":
				path = dir + "/../" + filepath.Base(dir) + "/synthetic-key"
			case "duplicate-slash":
				path = dir + strings.Repeat(string(os.PathSeparator), 2) + "synthetic-key"
			case "invalid-key-id":
				keyID = "invalid secret marker"
			}
			if changeErr != nil {
				t.Fatal(changeErr)
			}
			// O_NONBLOCK plus fstat must reject a FIFO before any read can wait.
			result := make(chan error, 1)
			go func() {
				s, err := LoadSigner(path, uid, keyID)
				if s != nil || err == nil {
					result <- errors.New("unsafe key accepted")
					return
				}
				result <- err
			}()
			select {
			case err := <-result:
				if err != ErrKey || err.Error() != "worker control: invalid key" || strings.Contains(err.Error(), path) {
					t.Fatal("loader did not return the fixed key error")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("key loader blocked on an unsafe file")
			}
		})
	}
}
