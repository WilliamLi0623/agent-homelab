//go:build linux && (amd64 || arm64)

package execenv

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

type publicationFile struct {
	stat syscall.Stat_t
	data string
}

// Compare leaf identity, metadata and bytes; reading may change atime, and
// creating/removing our stage necessarily changes the parent timestamps.
func publicationFiles(t *testing.T, dir string) map[string]publicationFile {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := make(map[string]publicationFile)
	for _, entry := range entries {
		p := filepath.Join(dir, entry.Name())
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = publicationFile{st, string(data)}
	}
	return files
}

func assertPublicationFiles(t *testing.T, dir string, want map[string]publicationFile) {
	t.Helper()
	got := publicationFiles(t, dir)
	for name, expected := range want {
		actual, ok := got[name]
		if !ok || actual.data != expected.data || !same(actual.stat, expected.stat) {
			t.Errorf("publication changed retained file %q", name)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("publication left unexpected file %q", name)
		}
	}
}

func publicationFixture(t *testing.T) (*Tree, string, FilePolicy) {
	t.Helper()
	tree, root, policy := fixture(t)
	dir := filepath.Join(root, "trusted")
	if err := os.WriteFile(filepath.Join(dir, ".stage-retained"), []byte("unrelated interrupted bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	return tree, dir, policy
}

func TestPublishFchownFailureCleansStage(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires an unprivileged uid to force a real fchown refusal")
	}
	tree, dir, policy := publicationFixture(t)
	before := publicationFiles(t, dir)
	policy.UID++
	if err := tree.Publish("/trusted/output", ".stage-output", []byte("synthetic private bytes"), policy); err != ErrFile {
		t.Fatalf("fchown refusal = %v, want ErrFile", err)
	}
	// Fchown is the first operation after exclusive stage creation. No hook
	// is involved: the kernel refuses a change to another uid for this caller.
	assertPublicationFiles(t, dir, before)
}

func assertPublicationStage(t *testing.T, dir, want string, policy FilePolicy) {
	t.Helper()
	stage, ok := publicationFiles(t, dir)[".stage-output"]
	if !ok || stage.data != want || stage.stat.Mode&syscall.S_IFMT != syscall.S_IFREG ||
		stage.stat.Uid != policy.UID || stage.stat.Gid != policy.GID || stage.stat.Mode&07777 != policy.Mode || stage.stat.Nlink != 1 {
		t.Fatal("fault seam did not reach this invocation's real stage with expected bytes and metadata")
	}
}

func TestPublishPostStageFailuresCleanStage(t *testing.T) {
	for _, failure := range []string{"write-error", "short-write", "sync", "rename"} {
		t.Run(failure, func(t *testing.T) {
			tree, dir, policy := publicationFixture(t)
			before := publicationFiles(t, dir)
			const payload = "synthetic private bytes"
			calls := 0
			hooks := &publishHooks{}
			switch failure {
			case "write-error", "short-write":
				hooks.write = func(f *os.File, data []byte) (int, error) {
					calls++
					assertPublicationStage(t, dir, "", policy)
					// Leave real payload bytes behind before injecting a write
					// failure (or a short write without an error).
					n, err := f.Write(data[:5])
					if err != nil || n != 5 {
						t.Fatal("could not write partial stage")
					}
					assertPublicationStage(t, dir, payload[:5], policy)
					if failure == "write-error" {
						return n, syscall.ENOSPC
					}
					return n, nil
				}
			case "sync":
				hooks.sync = func(f *os.File) error {
					calls++
					assertPublicationStage(t, dir, payload, policy)
					return syscall.EIO
				}
			case "rename":
				hooks.rename = func(parent int, old, new *byte) syscall.Errno {
					calls++
					assertPublicationStage(t, dir, payload, policy)
					return syscall.EXDEV
				}
			}
			if err := tree.publish("/trusted/output", ".stage-output", []byte(payload), policy, hooks); err != ErrFile {
				t.Errorf("post-stage refusal = %v, want ErrFile", err)
			}
			if calls != 1 {
				t.Errorf("fault seam calls = %d, want 1", calls)
			}
			assertPublicationFiles(t, dir, before)
		})
	}
}

func TestPublishNoReplaceAtRenameBoundary(t *testing.T) {
	tree, dir, policy := publicationFixture(t)
	want := publicationFiles(t, dir)
	const payload = "synthetic private bytes"
	calls := 0
	hooks := &publishHooks{beforeRename: func() {
		calls++
		assertPublicationStage(t, dir, payload, policy)
		// The destination was absent at the precheck. Introduce it only
		// after the stage is ready, immediately before the real renameat2.
		p := filepath.Join(dir, "output")
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString("independent destination"); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0640); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(946684800, 0)
		if err := os.Chtimes(p, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		want["output"] = publicationFiles(t, dir)["output"]
	}}
	if err := tree.publish("/trusted/output", ".stage-output", []byte(payload), policy, hooks); err != ErrFile {
		t.Errorf("destination introduced before rename: got %v, want ErrFile", err)
	}
	if calls != 1 {
		t.Errorf("rename boundary calls = %d, want 1", calls)
	}
	// Preserve the destination's bytes, inode, uid/gid, mode, nlink, size,
	// mtime and ctime; remove only our stage, leaving unrelated files intact.
	assertPublicationFiles(t, dir, want)
}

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
