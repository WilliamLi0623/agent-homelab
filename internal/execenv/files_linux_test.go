//go:build linux

package execenv

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func fixture(t *testing.T) (*Tree, string, FilePolicy) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := NewTree(root, uint32(os.Getuid()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tree.Close() })
	if err := os.Mkdir(filepath.Join(dir, "trusted"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trusted", "input"), []byte("synthetic"), 0600); err != nil {
		t.Fatal(err)
	}
	return tree, dir, FilePolicy{UID: uint32(os.Getuid()), GID: uint32(os.Getgid()), Mode: 0600, MaxBytes: 64}
}

func TestTrustedRead(t *testing.T) {
	tree, _, p := fixture(t)
	f, data, err := tree.OpenFile("/trusted/input", p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if string(data) != "synthetic" {
		t.Fatal("wrong bytes")
	}
	if err := f.Revalidate(); err != nil {
		t.Fatal(err)
	}
	flags, _, e := syscall.Syscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_GETFD, 0)
	if e != 0 || flags&syscall.FD_CLOEXEC == 0 {
		t.Fatal("descriptor not close-on-exec")
	}
}

func TestFileRefusals(t *testing.T) {
	cases := []string{"ancestor_symlink", "ancestor_writable", "sticky_writable", "leaf_symlink", "owner", "group", "mode", "hardlink", "setuid", "setgid", "sticky", "oversize", "directory", "fifo", "socket", "root_owner", "root_writable"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			tree, dir, p := fixture(t)
			leaf := filepath.Join(dir, "trusted", "input")
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "ancestor_symlink":
				must(os.Rename(filepath.Join(dir, "trusted"), filepath.Join(dir, "real")))
				must(os.Symlink("real", filepath.Join(dir, "trusted")))
			case "ancestor_writable":
				must(os.Chmod(filepath.Join(dir, "trusted"), 0770))
			case "sticky_writable":
				must(os.Chmod(filepath.Join(dir, "trusted"), os.ModeSticky|0777))
			case "leaf_symlink":
				must(os.Rename(leaf, leaf+"-real"))
				must(os.Symlink("input-real", leaf))
			case "owner":
				p.UID++
			case "group":
				p.GID++
			case "mode":
				must(os.Chmod(leaf, 0640))
			case "hardlink":
				must(os.Link(leaf, leaf+"-link"))
			case "setuid":
				must(os.Chmod(leaf, os.ModeSetuid|0600))
			case "setgid":
				must(os.Chmod(leaf, os.ModeSetgid|0600))
			case "sticky":
				must(os.Chmod(leaf, os.ModeSticky|0600))
			case "oversize":
				p.MaxBytes = 3
			case "directory":
				must(os.Remove(leaf))
				must(os.Mkdir(leaf, 0600))
			case "fifo":
				must(os.Remove(leaf))
				must(syscall.Mkfifo(leaf, 0600))
			case "socket":
				must(os.Remove(leaf))
				must(syscall.Mknod(leaf, syscall.S_IFSOCK|0600, 0))
			case "root_owner":
				tree.owner++
			case "root_writable":
				must(os.Chmod(dir, 0770))
			}
			f, data, err := tree.OpenFile("/trusted/input", p)
			if f != nil {
				f.Close()
			}
			if err != ErrFile || data != nil {
				t.Fatal("unsafe file accepted or error leaked")
			}
		})
	}
}

func TestFileChangedDuringRead(t *testing.T) {
	for _, kind := range []string{"replace", "modify", "mode", "unlink", "grow"} {
		t.Run(kind, func(t *testing.T) {
			tree, dir, p := fixture(t)
			leaf := filepath.Join(dir, "trusted", "input")
			before := time.Unix(946684800, 0)
			if kind == "modify" {
				if err := os.Chtimes(leaf, before, before); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			tree.afterRead = func() {
				calls++
				var err error
				switch kind {
				case "replace":
					err = os.Rename(leaf, leaf+"-old")
					if err == nil {
						err = os.WriteFile(leaf, []byte("substitute"), 0600)
					}
				case "modify":
					// Change size and mtime explicitly: a same-size rewrite can
					// leave both timestamps unchanged within one kernel tick.
					err = os.WriteFile(leaf, []byte("different size"), 0600)
					if err == nil {
						after := before.Add(24 * time.Hour)
						err = os.Chtimes(leaf, after, after)
					}
				case "mode":
					err = os.Chmod(leaf, 0644)
				case "unlink":
					err = os.Remove(leaf)
				case "grow":
					err = os.WriteFile(leaf, make([]byte, 65), 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			f, data, err := tree.OpenFile("/trusted/input", p)
			if f != nil {
				f.Close()
			}
			if err != ErrFile || data != nil || calls != 1 {
				t.Fatal("change accepted or retried")
			}
		})
	}
}

func TestLiteralPathsAndDirectory(t *testing.T) {
	tree, dir, p := fixture(t)
	for _, path := range []string{"", "trusted/input", "//trusted/input", "/trusted/../trusted/input", "/trusted/./input", "/trusted//input", "/trusted/input/", "/trusted/mark\x00er", "/trusted/back\\slash"} {
		f, _, err := tree.OpenFile(path, p)
		if f != nil {
			f.Close()
		}
		if err != ErrFile {
			t.Fatal("nonliteral path accepted")
		}
	}
	if err := tree.CheckDirectory("/trusted", p.UID, p.GID, 0700); err != nil {
		t.Fatal(err)
	}
	if err := tree.CheckDirectory("/trusted", p.UID+1, p.GID, 0700); err != ErrFile {
		t.Fatal("wrong owner accepted")
	}
	if err := os.Chmod(filepath.Join(dir, "trusted"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := tree.CheckDirectory("/trusted", p.UID, p.GID, 0700); err != ErrFile {
		t.Fatal("wrong mode accepted")
	}
}
