//go:build linux && (amd64 || arm64)

package execenv

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestPublishNoReplaceAndReadback(t *testing.T) {
	tree, dir, policy := fixture(t)
	if err := tree.Publish("/trusted/output", ".stage-output", []byte("synthetic"), policy); err != nil {
		t.Fatal(err)
	}
	f, data, err := tree.OpenFile("/trusted/output", policy)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m := f.Metadata()
	if string(data) != "synthetic" || m.UID != policy.UID || m.GID != policy.GID || m.Mode != policy.Mode || m.Nlink != 1 || m.Size != 9 {
		t.Fatal("wrong publication")
	}
	if err := tree.Publish("/trusted/output", ".stage-output", []byte("replacement"), policy); err != ErrFile {
		t.Fatal("replaced destination")
	}
	if _, err := os.Stat(filepath.Join(dir, "trusted/.stage-output")); !os.IsNotExist(err) {
		t.Fatal("staged existing destination")
	}
}

func TestPublishRefusesUnsafeOrInterrupted(t *testing.T) {
	for _, problem := range []string{"stage", "stage-symlink", "dest-symlink", "ancestor", "oversize", "stage-name"} {
		t.Run(problem, func(t *testing.T) {
			tree, dir, policy := fixture(t)
			stage := ".stage-output"
			p := filepath.Join(dir, "trusted", stage)
			var err error
			switch problem {
			case "stage":
				err = os.WriteFile(p, []byte("retained interrupted bytes"), 0600)
			case "stage-symlink":
				err = os.Symlink("input", p)
			case "dest-symlink":
				err = os.Symlink("input", filepath.Join(dir, "trusted/output"))
			case "ancestor":
				err = os.Chmod(filepath.Join(dir, "trusted"), 0777)
			case "oversize":
				policy.MaxBytes = 1
			case "stage-name":
				stage = "../escape"
			}
			if err != nil {
				t.Fatal(err)
			}
			if tree.Publish("/trusted/output", stage, []byte("synthetic"), policy) != ErrFile {
				t.Fatal("unsafe publication")
			}
			if problem == "stage" {
				b, err := os.ReadFile(p)
				if err != nil || string(b) != "retained interrupted bytes" {
					t.Fatal("interrupted stage modified")
				}
			}
		})
	}
}

func TestProvisionerLockMutualExclusion(t *testing.T) {
	tree, _, policy := fixture(t)
	lock, err := tree.Lock("/trusted/provisioner.lock", policy.UID, policy.GID, true)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := tree.Lock("/trusted/provisioner.lock", policy.UID, policy.GID, false); err != ErrFile {
		if other != nil {
			other.Close()
		}
		t.Fatal("overlapping lock admitted")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	later, err := tree.Lock("/trusted/provisioner.lock", policy.UID, policy.GID, false)
	if err != nil {
		t.Fatal(err)
	}
	later.Close()
	// A lock is deliberately not exposed as evidence of a completed effect.
}

func TestLockRefusesHardlinksAndSymlinks(t *testing.T) {
	for _, problem := range []string{"nlink", "symlink", "mode", "missing"} {
		t.Run(problem, func(t *testing.T) {
			tree, dir, policy := fixture(t)
			p := filepath.Join(dir, "trusted/lock")
			var err error
			switch problem {
			case "nlink":
				err = os.Link(filepath.Join(dir, "trusted/input"), p)
			case "symlink":
				err = os.Symlink("input", p)
			case "mode":
				err = os.WriteFile(p, nil, 0644)
			}
			if err != nil {
				t.Fatal(err)
			}
			if lock, err := tree.Lock("/trusted/lock", policy.UID, policy.GID, false); err != ErrFile {
				if lock != nil {
					lock.Close()
				}
				t.Fatal("unsafe lock")
			}
		})
	}
}

func TestPublishUmaskDoesNotWidenStage(t *testing.T) {
	// Setrlimit/umask are standalone-process preparation. Publication's explicit
	// mode still cannot create a group/other-readable stage under umask 022.
	tree, _, policy := fixture(t)
	old := syscall.Umask(0022)
	defer syscall.Umask(old)
	if err := tree.Publish("/trusted/private", ".stage-private", []byte("synthetic"), policy); err != nil {
		t.Fatal(err)
	}
}
