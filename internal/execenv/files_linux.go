//go:build linux

package execenv

import (
	"io"
	"os"
	"path"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// FilePolicy is an exact leaf policy, including group ownership. MaxBytes is
// mandatory; callers choose a finite bound appropriate to the payload.
type FilePolicy struct {
	UID, GID uint32
	Mode     uint32
	MaxBytes int64
}

// Tree walks absolute literal paths relative to a retained trusted root.
// Privileged production callers MUST use OpenRoot (the actual /). NewTree is
// also useful to test the identical walker in an isolated, unprivileged tree.
type Tree struct {
	root      *os.File
	owner     uint32
	afterRead func()
}

func OpenRoot(owner uint32) (*Tree, error) {
	fd, err := syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrFile
	}
	return NewTree(os.NewFile(uintptr(fd), "root"), owner)
}

// NewTree takes ownership of root, including on failure. The hook remains
// unexported and nil in production; tests use it between the first check (and
// read, for files) and the final revalidation.
func NewTree(root *os.File, owner uint32) (*Tree, error) {
	if root == nil {
		return nil, ErrFile
	}
	var st syscall.Stat_t
	if syscall.Fstat(int(root.Fd()), &st) != nil || !trustedDir(st, owner) {
		root.Close()
		return nil, ErrFile
	}
	return &Tree{root: root, owner: owner}, nil
}
func (t *Tree) Close() error { return t.root.Close() }

func literal(p string) bool {
	if !strings.HasPrefix(p, "/") || path.Clean(p) != p {
		return false
	}
	for _, c := range []byte(p) {
		if c <= 32 || c > 126 || strings.ContainsRune("\\$`\"'", rune(c)) {
			return false
		}
	}
	return true
}
func trustedDir(st syscall.Stat_t, owner uint32) bool {
	return st.Mode&syscall.S_IFMT == syscall.S_IFDIR && st.Uid == owner && st.Mode&0022 == 0 && st.Mode&07000 == 0
}
func same(a, b syscall.Stat_t) bool {
	// Compare the FH-3 fields explicitly; reading may update atime.
	return (a).Dev == (b).Dev && a.Ino == b.Ino && a.Size == b.Size &&
		a.Mode == b.Mode && a.Uid == b.Uid && a.Gid == b.Gid &&
		a.Nlink == b.Nlink && a.Mtim == b.Mtim && a.Ctim == b.Ctim
}

// Every retained ancestor is revalidated after use, including rename/metadata
// changes during the read. Nothing is reopened by a concatenated host path.
type ancestry struct {
	files []*os.File
	stats []syscall.Stat_t
	names []string // names[i] is the entry of files[i] that was opened next
}

// sameEntry reports whether name, resolved again below the retained parent without
// following a link, is still the opened object. Timestamps cannot prove this: a
// rename and a substitute within one kernel tick may leave every one unchanged.
func sameEntry(parent *os.File, name string, opened syscall.Stat_t) bool {
	var st unix.Stat_t
	return unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		(st).Dev == (opened).Dev && st.Ino == opened.Ino
}

func (a *ancestry) close() {
	for _, f := range a.files {
		f.Close()
	}
}
func (a *ancestry) unchanged() bool {
	for i, f := range a.files {
		var st syscall.Stat_t
		if syscall.Fstat(int(f.Fd()), &st) != nil || !same(a.stats[i], st) {
			return false
		}
		if i > 0 && !sameEntry(a.files[i-1], a.names[i-1], a.stats[i]) {
			return false
		}
	}
	return true
}
func (t *Tree) parent(p string) (*ancestry, string, error) {
	if !literal(p) || p == "/" {
		return nil, "", ErrFile
	}
	fd, err := syscall.Openat(int(t.root.Fd()), ".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", ErrFile
	}
	a := &ancestry{}
	parts := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i := 0; ; i++ {
		f := os.NewFile(uintptr(fd), "ancestor")
		a.files = append(a.files, f)
		var st syscall.Stat_t
		if syscall.Fstat(fd, &st) != nil || !trustedDir(st, t.owner) {
			a.close()
			return nil, "", ErrFile
		}
		a.stats = append(a.stats, st)
		if i == len(parts)-1 {
			return a, parts[i], nil
		}
		a.names = append(a.names, parts[i])
		fd, err = syscall.Openat(fd, parts[i], syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			a.close()
			return nil, "", ErrFile
		}
	}
}

// File retains the checked descriptor and metadata; execution uses Fd, never
// the pathname. Revalidate detects changes since its original bounded read.
type File struct {
	file *os.File
	stat syscall.Stat_t
}

func (f *File) Fd() uintptr  { return f.file.Fd() }
func (f *File) Close() error { return f.file.Close() }
func (f *File) Metadata() Metadata {
	return Metadata{UID: f.stat.Uid, GID: f.stat.Gid, Mode: f.stat.Mode & 07777, Nlink: uint64(f.stat.Nlink), Size: f.stat.Size}
}
func (f *File) Revalidate() error {
	var st syscall.Stat_t
	if syscall.Fstat(int(f.Fd()), &st) != nil || !same(f.stat, st) {
		return ErrFile
	}
	return nil
}
func (t *Tree) OpenFile(p string, policy FilePolicy) (*File, []byte, error) {
	if policy.MaxBytes <= 0 || policy.MaxBytes > 1<<30 || policy.Mode&^0777 != 0 {
		return nil, nil, ErrFile
	}
	a, leaf, err := t.parent(p)
	if err != nil {
		return nil, nil, ErrFile
	}
	defer a.close()
	parent := a.files[len(a.files)-1]
	flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	fd, err := syscall.Openat(int(parent.Fd()), leaf, flags, 0)
	if err != nil {
		return nil, nil, ErrFile
	}
	f := &File{file: os.NewFile(uintptr(fd), "input")}
	success := false
	defer func() {
		if !success {
			f.Close()
		}
	}()
	st := &f.stat
	if syscall.Fstat(fd, st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Nlink != 1 || st.Uid != policy.UID || st.Gid != policy.GID || st.Mode&07777 != policy.Mode || st.Size < 0 || st.Size > policy.MaxBytes {
		return nil, nil, ErrFile
	}
	data, err := io.ReadAll(io.LimitReader(f.file, policy.MaxBytes+1))
	if t.afterRead != nil {
		t.afterRead()
	}
	if err != nil || int64(len(data)) != st.Size || f.Revalidate() != nil || !sameEntry(parent, leaf, *st) || !a.unchanged() {
		return nil, nil, ErrFile
	}
	success = true
	return f, data, nil
}
func (t *Tree) CheckDirectory(p string, uid, gid, mode uint32) error {
	if mode&^0777 != 0 {
		return ErrFile
	}
	a, leaf, err := t.parent(p)
	if err != nil {
		return ErrFile
	}
	defer a.close()
	parent := a.files[len(a.files)-1]
	fd, err := syscall.Openat(int(parent.Fd()), leaf, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return ErrFile
	}
	defer syscall.Close(fd)
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFDIR || st.Mode&07777 != mode || st.Uid != uid || st.Gid != gid {
		return ErrFile
	}
	if t.afterRead != nil {
		t.afterRead()
	}
	if !sameEntry(parent, leaf, st) || !a.unchanged() {
		return ErrFile
	}
	return nil
}
