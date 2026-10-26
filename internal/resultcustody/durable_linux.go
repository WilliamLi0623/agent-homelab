//go:build linux

package resultcustody

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Quota reserves the maximum bundle size for every attempted key, including
// incomplete transfers. It cannot be reclaimed by retry, restart or a new key.
const CustodyQuotaBytes int64 = 1 << 30

type DurableFilesystem struct {
	root     string
	identity os.FileInfo
	// Deterministic persistence fault cuts for package tests; never configurable.
	fault func(string) error
}

func custodyDir(path string) (*os.File, error) {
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
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&07777 != 0700 || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
		f.Close()
		return nil, ErrCustody
	}
	return f, nil
}

// NewDurableFilesystem uses an existing private root. X1 additionally pins its
// trusted ancestry and separation from the ops journal before production use.
func NewDurableFilesystem(root string) (*DurableFilesystem, error) {
	f, err := custodyDir(root)
	if err != nil {
		return nil, ErrCustody
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, ErrCustody
	}
	return &DurableFilesystem{root: root, identity: info}, nil
}

func (s *DurableFilesystem) locked(ctx context.Context) (*os.File, error) {
	f, err := custodyDir(s.root)
	if err != nil {
		return nil, ErrCustody
	}
	st, err := f.Stat()
	if err != nil || !os.SameFile(st, s.identity) {
		f.Close()
		return nil, ErrCustody
	}
	for {
		if ctx.Err() != nil {
			f.Close()
			return nil, ErrCustody
		}
		err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			return f, nil
		}
		if err != unix.EWOULDBLOCK {
			f.Close()
			return nil, ErrCustody
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ErrCustody
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (s *DurableFilesystem) cut(stage string) error {
	if s.fault != nil {
		return s.fault(stage)
	}
	return nil
}

func keyName(key string) string { sum := sha256.Sum256([]byte(key)); return hex.EncodeToString(sum[:]) }

func openMember(dir *os.File, name string, create bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	if create {
		flags = unix.O_WRONLY | unix.O_CREAT | unix.O_EXCL | unix.O_NOFOLLOW | unix.O_CLOEXEC
	}
	fd, err := unix.Openat(int(dir.Fd()), name, flags, 0600)
	if err != nil {
		return nil, ErrCustody
	}
	f := os.NewFile(uintptr(fd), name)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Mode&07777 != 0600 || st.Nlink != 1 || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
		f.Close()
		return nil, ErrCustody
	}
	return f, nil
}

func keyDir(root *os.File, key string) (*os.File, error) {
	fd, err := unix.Openat(int(root.Fd()), keyName(key), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err == unix.ENOENT {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, ErrCustody
	}
	f := os.NewFile(uintptr(fd), "custody-key")
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&07777 != 0700 || (st.Uid != 0 && st.Uid != uint32(os.Geteuid())) {
		f.Close()
		return nil, ErrCustody
	}
	return f, nil
}

func (s *DurableFilesystem) publish(dir *os.File, name string, src io.Reader, max int64) error {
	// No partial file appears at its committed name. Failed staging files stay
	// as evidence under the exclusive key and are never overwritten or retried.
	f, err := openMember(dir, name+".pending", true)
	if err != nil {
		return ErrCustody
	}
	n, err := io.Copy(f, io.LimitReader(src, max+1))
	if err == nil && n <= max && (!strings.HasSuffix(name, ".bundle") || n == max) {
		err = f.Sync()
	} else {
		err = ErrCustody
	}
	ce := f.Close()
	if err != nil || ce != nil || s.cut(name+":file_synced") != nil {
		return ErrCustody
	}
	if unix.Renameat2(int(dir.Fd()), name+".pending", int(dir.Fd()), name, unix.RENAME_NOREPLACE) != nil {
		return ErrCustody
	}
	if dir.Sync() != nil || s.cut(name+":dir_synced") != nil {
		return ErrCustody
	}
	return nil
}

func (s *DurableFilesystem) Put(ctx context.Context, r Receipt, src io.Reader) error {
	if r.Validate() != nil {
		return ErrCustody
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	root, err := s.locked(ctx)
	if err != nil {
		return ErrCustody
	}
	defer root.Close()
	entries, err := root.ReadDir(int(CustodyQuotaBytes/MaxBundleSize) + 1)
	if err != nil && !errors.Is(err, io.EOF) || int64(len(entries)+1)*MaxBundleSize > CustodyQuotaBytes {
		return ErrCustody
	}
	for _, e := range entries {
		if !hashPattern.MatchString(e.Name()) || !e.IsDir() {
			return ErrCustody
		}
	}
	if unix.Mkdirat(int(root.Fd()), keyName(r.Key), 0700) != nil || root.Sync() != nil || s.cut("key:dir_synced") != nil {
		return ErrCustody
	}
	dir, err := keyDir(root, r.Key)
	if err != nil {
		return ErrCustody
	}
	defer dir.Close()
	b, _ := json.Marshal(r)
	if s.publish(dir, "intent.json", strings.NewReader(string(b)), 8192) != nil {
		return ErrCustody
	}
	name := r.SHA256 + ".bundle"
	if s.publish(dir, name, &contextReader{ctx, src}, r.Size) != nil {
		return ErrCustody
	}
	f, err := openMember(dir, name, false)
	if err != nil {
		return ErrCustody
	}
	err = verifyReader(ctx, f, r)
	f.Close()
	if err != nil || s.cut("bundle:verified") != nil {
		return ErrCustody
	}
	if s.publish(dir, "receipt.json", strings.NewReader(string(b)), 8192) != nil {
		return ErrCustody
	}
	return nil
}

func readMember(dir *os.File, name string) ([]byte, error) {
	f, err := openMember(dir, name, false)
	if err != nil {
		return nil, ErrCustody
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 8193))
	if err != nil || len(b) > 8192 {
		return nil, ErrCustody
	}
	return b, nil
}

func (s *DurableFilesystem) Read(ctx context.Context, key string) (Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	root, err := s.locked(ctx)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer root.Close()
	dir, err := keyDir(root, key)
	if err != nil {
		return Receipt{}, err
	}
	defer dir.Close()
	var r Receipt
	b, err := readMember(dir, "receipt.json")
	if err != nil || json.Unmarshal(b, &r) != nil || r.Key != key || r.Validate() != nil {
		return Receipt{}, ErrCustody
	}
	canonical, _ := json.Marshal(r)
	intent, err := readMember(dir, "intent.json")
	if err != nil || string(canonical) != string(b) || string(intent) != string(b) {
		return Receipt{}, ErrCustody
	}
	f, err := openMember(dir, r.SHA256+".bundle", false)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer f.Close()
	if verifyReader(ctx, f, r) != nil {
		return Receipt{}, ErrCustody
	}
	// A prior rename may have become visible before its directory fsync failed.
	// Readback must establish durability too, not confuse visibility with custody.
	// This repeats no transfer or publication and changes no record bytes.
	if dir.Sync() != nil || root.Sync() != nil {
		return Receipt{}, ErrCustody
	}
	return r, nil
}
