//go:build linux

package controllercustody

import (
	"context"
	"errors"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func openDirectory(path string, owner uint32) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, ErrCustody
	}
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, ErrCustody
	}
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if e != nil {
			return nil, ErrCustody
		}
		fd = next
	}
	f := os.NewFile(uintptr(fd), path)
	if secureStat(f, owner, true) != nil {
		f.Close()
		return nil, ErrCustody
	}
	return f, nil
}
func secureStat(f *os.File, owner uint32, directory bool) error {
	var st unix.Stat_t
	if unix.Fstat(int(f.Fd()), &st) != nil || st.Uid != owner {
		return ErrCustody
	}
	if directory {
		if st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&07777 != 0700 {
			return ErrCustody
		}
	} else if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Nlink != 1 {
		return ErrCustody
	}
	return nil
}
func openDirAt(parent *os.File, name string, owner uint32) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if err == unix.ENOENT {
			return nil, os.ErrNotExist
		}
		return nil, ErrCustody
	}
	f := os.NewFile(uintptr(fd), name)
	if secureStat(f, owner, true) != nil {
		f.Close()
		return nil, ErrCustody
	}
	return f, nil
}
func openFileAt(parent *os.File, name string, owner uint32, create bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	if create {
		flags = unix.O_RDWR | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	fd, err := unix.Openat(int(parent.Fd()), name, flags, 0600)
	if err != nil {
		if err == unix.ENOENT {
			return nil, os.ErrNotExist
		}
		return nil, ErrCustody
	}
	f := os.NewFile(uintptr(fd), name)
	if secureStat(f, owner, false) != nil {
		f.Close()
		return nil, ErrCustody
	}
	return f, nil
}
func readAt(parent *os.File, name string, owner uint32, limit int64) ([]byte, error) {
	f, err := openFileAt(parent, name, owner, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, ErrCustody
	}
	return data, nil
}
func existsAt(parent *os.File, name string) (bool, error) {
	var st unix.Stat_t
	err := unix.Fstatat(int(parent.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err == unix.ENOENT {
		return false, nil
	}
	if err != nil {
		return false, ErrCustody
	}
	return true, nil
}
func renameExclusive(dir *os.File, from, to string) error {
	if unix.Renameat2(int(dir.Fd()), from, int(dir.Fd()), to, unix.RENAME_NOREPLACE) != nil {
		return ErrCustody
	}
	return nil
}

func (s *Store) locked(ctx context.Context) (*os.File, error) {
	if ctx == nil {
		return nil, ErrCustody
	}
	root, err := openDirectory(s.root, s.owner)
	if err != nil {
		return nil, ErrCustody
	}
	info, err := root.Stat()
	if err != nil || !os.SameFile(info, s.identity) {
		root.Close()
		return nil, ErrCustody
	}
	for {
		if ctx.Err() != nil {
			root.Close()
			return nil, ErrCustody
		}
		err = unix.Flock(int(root.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return root, nil
		}
		if err != unix.EWOULDBLOCK {
			root.Close()
			return nil, ErrCustody
		}
		select {
		case <-ctx.Done():
			root.Close()
			return nil, ErrCustody
		case <-time.After(10 * time.Millisecond):
		}
	}
}
func (s *Store) sync(f *os.File, stage string) error {
	if f.Sync() != nil {
		return ErrCustody
	}
	if s.fault != nil && s.fault(stage) != nil {
		return ErrCustody
	}
	return nil
}
func (s *Store) publishBytes(dir *os.File, name string, data []byte) error {
	f, err := openFileAt(dir, name+".pending", s.owner, true)
	if err != nil {
		return ErrCustody
	}
	_, err = f.Write(data)
	if err == nil {
		err = s.sync(f, name+":file_synced")
	}
	ce := f.Close()
	if err != nil || ce != nil {
		return ErrCustody
	}
	if renameExclusive(dir, name+".pending", name) != nil {
		return ErrCustody
	}
	return s.sync(dir, name+":dir_synced")
}
func (s *Store) reserve(root *os.File, key string) error {
	entries, err := root.ReadDir(-1)
	if err != nil {
		return ErrCustody
	}
	// Failed, partial and empty keys consume the same reservation as an
	// unfinished successful key until their custody is settled.
	var live, settled int64
	for _, e := range entries {
		if !exactHex(e.Name(), 64) || !e.IsDir() {
			return ErrCustody
		}
		used, done, err := s.usage(root, e.Name())
		if err != nil {
			return ErrCustody
		}
		if done {
			settled += used
		} else {
			live++
		}
	}
	// Admission always uses the configured limits, also from a key-scoped view.
	per := reservation(s.admission)
	if (live+1) > s.admission.QuotaBytes/per || settled > s.admission.QuotaBytes+s.admission.RetainedQuotaBytes-(live+1)*per {
		return ErrCustody
	}
	if unix.Mkdirat(int(root.Fd()), key, 0700) != nil {
		return ErrCustody
	}
	return s.sync(root, "key:dir_synced")
}

// usage classifies one root entry. A key with a published receipt (written
// only after full verification) or a recorded invalid verdict, and an archive holding exactly one preserved
// repo.pending receive no further bytes; they are settled and charged their
// actual bytes. Every other entry is live and keeps a worst-case reservation.
func (s *Store) usage(root *os.File, name string) (int64, bool, error) {
	dir, err := openDirAt(root, name, s.owner)
	if err != nil {
		return 0, false, ErrCustody
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return 0, false, ErrCustody
	}
	settled := len(entries) == 1 && entries[0].Name() == "repo.pending" && entries[0].IsDir()
	for _, e := range entries {
		settled = settled || e.Name() == "receipt.json" || e.Name() == "invalid.json"
	}
	if !settled {
		return 0, false, nil
	}
	var total int64
	var members uint32
	if s.treeBytes(dir, &total, &members) != nil {
		return 0, false, ErrCustody
	}
	return total, true, nil
}

// treeBytes sums regular-file sizes without following links. A tree beyond
// the bounds any key can reach under the package ceilings fails closed.
func (s *Store) treeBytes(dir *os.File, total *int64, members *uint32) error {
	if _, err := dir.Seek(0, io.SeekStart); err != nil {
		return ErrCustody
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return ErrCustody
	}
	for _, entry := range entries {
		*members++
		if *members > ceilingObjects*4+256 {
			return ErrCustody
		}
		var st unix.Stat_t
		if unix.Fstatat(int(dir.Fd()), entry.Name(), &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
			return ErrCustody
		}
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			*total += st.Size
			if *total > reservation(Limits{MaxExpandedBytes: ceilingExpandedBytes, MaxObjects: ceilingObjects}) {
				return ErrCustody
			}
			continue
		}
		fd, e := unix.Openat(int(dir.Fd()), entry.Name(), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if e != nil {
			return ErrCustody
		}
		child := os.NewFile(uintptr(fd), entry.Name())
		e = s.treeBytes(child, total, members)
		child.Close()
		if e != nil {
			return ErrCustody
		}
	}
	return nil
}

// onlyEntries reports whether dir holds no names outside allowed.
func onlyEntries(dir *os.File, allowed ...string) (bool, error) {
	if _, err := dir.Seek(0, io.SeekStart); err != nil {
		return false, ErrCustody
	}
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return false, ErrCustody
	}
next:
	for _, name := range names {
		for _, a := range allowed {
			if name == a {
				continue next
			}
		}
		return false, nil
	}
	return true, nil
}

// discardFile removes one unpublished, unverified regular file and makes the
// removal durable. A missing file is already discarded.
func (s *Store) discardFile(dir *os.File, name, stage string) error {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err == unix.ENOENT {
		return nil
	}
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Uid != s.owner || unix.Unlinkat(int(dir.Fd()), name, 0) != nil {
		return ErrCustody
	}
	return s.sync(dir, stage)
}

// removeTree removes an unpublished staging tree without following links.
// It is idempotent: a crash part way leaves a smaller tree removed next time.
func (s *Store) removeTree(parent *os.File, name string) error {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return ErrCustody
	}
	dir := os.NewFile(uintptr(fd), name)
	// Staging made by Git before normalization may have wider modes; only the
	// owner and the no-follow descriptor walk are required to remove it.
	var self unix.Stat_t
	if unix.Fstat(fd, &self) != nil || self.Uid != s.owner {
		dir.Close()
		return ErrCustody
	}
	names, err := dir.Readdirnames(-1)
	if err == nil && len(names) > int(s.limits.MaxObjects)*4+256 {
		err = ErrCustody
	}
	for _, child := range names {
		if err != nil {
			break
		}
		var st unix.Stat_t
		if unix.Fstatat(fd, child, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Uid != s.owner {
			err = ErrCustody
		} else if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			err = s.removeTree(dir, child)
		} else if unix.Unlinkat(fd, child, 0) != nil {
			err = ErrCustody
		}
	}
	dir.Close()
	if err != nil || unix.Unlinkat(int(parent.Fd()), name, unix.AT_REMOVEDIR) != nil {
		return ErrCustody
	}
	return nil
}

// walkBare never follows a peer-controlled member. New Git-created files are
// normalized only inside exclusive staging; published repositories require exact
// modes. Every byte and member counts toward the reserved disk budget.
func (s *Store) walkBare(dir *os.File, label string, normalize, syncFiles bool, total *int64, members *uint32) error {
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return ErrCustody
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		name := entry.Name()
		*members++
		if *members > s.limits.MaxObjects*4+128 {
			return ErrCustody
		}
		var st unix.Stat_t
		if unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Uid != s.owner {
			return ErrCustody
		}
		isDir := st.Mode&unix.S_IFMT == unix.S_IFDIR
		if !isDir && (st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1) {
			return ErrCustody
		}
		flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
		if isDir {
			flags |= unix.O_DIRECTORY
		}
		fd, e := unix.Openat(int(dir.Fd()), name, flags, 0)
		if e != nil {
			return ErrCustody
		}
		f := os.NewFile(uintptr(fd), name)
		mode := os.FileMode(0600)
		if isDir {
			mode = 0700
		}
		if normalize && f.Chmod(mode) != nil {
			f.Close()
			return ErrCustody
		}
		if secureStat(f, s.owner, isDir) != nil {
			f.Close()
			return ErrCustody
		}
		if isDir {
			e = s.walkBare(f, label+"/"+name, normalize, syncFiles, total, members)
		} else {
			*total += st.Size
			if *total > reservation(s.limits)-workerBundleReserve {
				e = ErrCustody
			} else if syncFiles {
				e = s.sync(f, label+"/"+name+":file_synced")
			}
		}
		f.Close()
		if e != nil {
			return ErrCustody
		}
	}
	if syncFiles {
		return s.sync(dir, label+":dir_synced")
	}
	return nil
}

const workerBundleReserve int64 = 64 << 20

func (s *Store) checkBareTree(dir *os.File, label string, normalize, syncFiles bool) error {
	var total int64
	var members uint32
	return s.walkBare(dir, label, normalize, syncFiles, &total, &members)
}

// readTransfer respects cancellation even for a Reader that blocks forever.
// A closable source is asked to close on timeout. An uncooperative source can
// leave one read and one close goroutine per failed, quota-charged key; neither
// can write retained files or prevent this operation from observing its deadline.
func readTransfer(ctx context.Context, source io.Reader, p []byte) (int, error) {
	if ctx.Err() != nil {
		return 0, ErrCustody
	}
	type result struct {
		data []byte
		n    int
		err  error
	}
	done := make(chan result, 1)
	buffer := make([]byte, len(p))
	go func() { n, err := source.Read(buffer); done <- result{buffer, n, err} }()
	select {
	case <-ctx.Done():
		if c, ok := source.(io.Closer); ok {
			go func() { _ = c.Close() }()
		}
		return 0, ErrCustody
	case r := <-done:
		if r.n < 0 || r.n > len(p) {
			return 0, ErrCustody
		}
		copy(p, r.data[:r.n])
		return r.n, r.err
	}
}
func copyTransfer(ctx context.Context, dst io.Writer, src io.Reader, limit int64) (int64, error) {
	var written int64
	buffer := make([]byte, 32<<10)
	zeroReads := 0
	for written <= limit {
		want := int64(len(buffer))
		if want > limit+1-written {
			want = limit + 1 - written
		}
		n, err := readTransfer(ctx, src, buffer[:want])
		if n > 0 {
			zeroReads = 0
			count, e := dst.Write(buffer[:n])
			written += int64(count)
			if e != nil || count != n {
				return written, ErrCustody
			}
		} else {
			zeroReads++
			if zeroReads > 100 {
				return written, ErrCustody
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return written, nil
			}
			return written, ErrCustody
		}
		if written > limit {
			return written, ErrCustody
		}
	}
	return written, ErrCustody
}
