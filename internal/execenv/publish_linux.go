//go:build linux && (amd64 || arm64)

package execenv

import (
	"bytes"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

func existsAt(parent int, name string) (bool, error) {
	const oPath = 0x200000
	fd, err := syscall.Openat(parent, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err == syscall.ENOENT {
		return false, nil
	}
	if err != nil {
		return false, ErrFile
	}
	syscall.Close(fd)
	return true, nil
}

// Publish implements FH-5..7 in an already provisioned trusted directory.
// Validation must finish before calling. A retained stage from an interrupted
// process is refused, never removed or reused. Only this invocation's own
// unpublished stage is cleaned on an ordinary error return.
func (t *Tree) Publish(p, stage string, data []byte, policy FilePolicy) error {
	if policy.MaxBytes <= 0 || int64(len(data)) > policy.MaxBytes || policy.Mode & ^uint32(0777) != 0 ||
		!strings.HasPrefix(stage, ".stage-") || strings.ContainsRune(stage, '/') || strings.ContainsRune(stage, '\\') || strings.ContainsRune(stage, 0) || !literal("/"+stage) {
		return ErrFile
	}
	a, leaf, err := t.parent(p)
	if err != nil {
		return ErrFile
	}
	defer a.close()
	parent := int(a.files[len(a.files)-1].Fd())
	for _, name := range []string{leaf, stage} {
		exists, err := existsAt(parent, name)
		if err != nil || exists {
			return ErrFile
		}
	}
	if !a.unchanged() {
		return ErrFile
	}
	fd, err := syscall.Openat(parent, stage, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return ErrFile
	}
	f := os.NewFile(uintptr(fd), "stage")
	defer f.Close()
	published := false
	defer func() {
		if !published {
			// The directory and lock are retained; no other provisioner owns
			// this name. Interrupted stages never reach this cleanup.
			syscall.Unlinkat(parent, stage)
			syscall.Fsync(parent)
		}
	}()
	if syscall.Fchown(fd, int(policy.UID), int(policy.GID)) != nil || syscall.Fchmod(fd, policy.Mode) != nil {
		return ErrFile
	}
	if n, err := f.Write(data); err != nil || n != len(data) {
		return ErrFile
	}
	if f.Sync() != nil {
		return ErrFile
	}
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Nlink != 1 ||
		st.Uid != policy.UID || st.Gid != policy.GID || st.Mode&07777 != policy.Mode || st.Size != int64(len(data)) {
		return ErrFile
	}
	// Our stage changed the parent timestamps, but not its identity or trust.
	for i, dir := range a.files {
		var current syscall.Stat_t
		if syscall.Fstat(int(dir.Fd()), &current) != nil || !trustedDir(current, t.owner) || (current).Dev != (a.stats[i]).Dev || current.Ino != a.stats[i].Ino || current.Mode != a.stats[i].Mode || current.Gid != a.stats[i].Gid {
			return ErrFile
		}
	}
	old, err1 := syscall.BytePtrFromString(stage)
	new, err2 := syscall.BytePtrFromString(leaf)
	if err1 != nil || err2 != nil {
		return ErrFile
	}
	const renameNoReplace = 1
	_, _, errno := syscall.Syscall6(renameat2Number, uintptr(parent), uintptr(unsafe.Pointer(old)), uintptr(parent), uintptr(unsafe.Pointer(new)), renameNoReplace, 0)
	if errno != 0 {
		return ErrFile
	}
	published = true
	// A failure after rename is deliberately not undone or retried. The
	// caller reports refusal, and the helper must hold this slot.
	if syscall.Fsync(parent) != nil {
		return ErrFile
	}
	readback, actual, err := t.OpenFile(p, policy)
	if err != nil {
		return ErrFile
	}
	defer readback.Close()
	if !bytes.Equal(actual, data) {
		return ErrFile
	}
	return nil
}

// Lock is mutual exclusion only. Check callers pass create=false, so a check
// cannot create or repair even a missing lock file. Install creates it only
// after receiving and validating a complete frame. Locks never prove G.
func (t *Tree) Lock(p string, uid, gid uint32, create bool) (*os.File, error) {
	a, leaf, err := t.parent(p)
	if err != nil {
		return nil, ErrFile
	}
	defer a.close()
	parent := int(a.files[len(a.files)-1].Fd())
	flags := syscall.O_RDWR | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	fd, err := syscall.Openat(parent, leaf, flags, 0)
	created := false
	if err == syscall.ENOENT && create {
		fd, err = syscall.Openat(parent, leaf, flags|syscall.O_CREAT|syscall.O_EXCL, 0600)
		created = err == nil
		if err == syscall.EEXIST {
			fd, err = syscall.Openat(parent, leaf, flags, 0)
		}
	}
	if err != nil {
		return nil, ErrFile
	}
	f := os.NewFile(uintptr(fd), "provisioner-lock")
	fail := func() (*os.File, error) { f.Close(); return nil, ErrFile }
	if created {
		if syscall.Fchown(fd, int(uid), int(gid)) != nil || syscall.Fchmod(fd, 0600) != nil || f.Sync() != nil || syscall.Fsync(parent) != nil {
			return fail()
		}
	}
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Mode&07777 != 0600 || st.Nlink != 1 || st.Uid != uid || st.Gid != gid || st.Size != 0 {
		return fail()
	}
	if !created && !a.unchanged() {
		return fail()
	}
	if syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return fail()
	}
	return f, nil
}
