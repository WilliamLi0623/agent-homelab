// Package resultcustody implements bounded independent result verification.
// DurableFilesystem is the production adapter; Filesystem is the W2 test fake.
package resultcustody

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MaxBundleSize int64 = 64 << 20

var ErrCustody = errors.New("result custody unverified")

// Match W1's distinct card and run domains; a valid card can be longer than a run.
var cardIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,95}$`)
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commitPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Receipt binds retained bytes to an exact attempt and request. Reference is a
// content-derived locator, not a signature or evidence without storage readback.
type Receipt struct {
	Reference   string
	Key         string
	RequestHash string
	CardID      string
	Attempt     int64
	RunID       string
	Status      string
	Base        string
	Result      string
	SHA256      string
	Size        int64
}

func (r Receipt) reference() string {
	r.Reference = ""
	b, _ := json.Marshal(r)
	sum := sha256.Sum256(b)
	return "c-" + hex.EncodeToString(sum[:24])
}
func Seal(r Receipt) Receipt { r.Reference = r.reference(); return r }
func (r Receipt) Validate() error {
	if !cardIDPattern.MatchString(r.CardID) || !runIDPattern.MatchString(r.RunID) || r.Attempt < 1 || r.Attempt > 2147483647 ||
		r.Key != r.CardID+":attempt:"+strconv.FormatInt(r.Attempt, 10)+":collect" || !hashPattern.MatchString(r.RequestHash) ||
		!commitPattern.MatchString(r.Base) || !commitPattern.MatchString(r.Result) || len(r.Base) != len(r.Result) ||
		!hashPattern.MatchString(r.SHA256) || r.Size <= 0 || r.Size > MaxBundleSize || r.Reference != r.reference() ||
		(r.Status != "done" && r.Status != "failed" && r.Status != "canceled") {
		return ErrCustody
	}
	return nil
}

// Put may be submitted once per key. An uncertain outcome is resolved only by
// Read; an incomplete key is not permission to repeat the transfer. Read checks
// bytes and imports into an empty repository on every call, independent of source.
type Storage interface {
	Put(context.Context, Receipt, io.Reader) error
	Read(context.Context, string) (Receipt, error)
}

type Filesystem struct{ root string }

func NewFilesystem(root string) (*Filesystem, error) {
	if !filepath.IsAbs(root) {
		return nil, ErrCustody
	}
	st, err := os.Lstat(root)
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, ErrCustody
	}
	return &Filesystem{root: root}, nil
}
func (s *Filesystem) keyPath(key string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(s.root, hex.EncodeToString(sum[:]))
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func writeFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}
func (s *Filesystem) Put(ctx context.Context, r Receipt, src io.Reader) error {
	if r.Validate() != nil || ctx.Err() != nil {
		return ErrCustody
	}
	dir := s.keyPath(r.Key)
	// The directory is the durable, exclusive intent. Never remove it on failure.
	if os.Mkdir(dir, 0700) != nil || syncDir(s.root) != nil {
		return ErrCustody
	}
	b, _ := json.Marshal(r)
	if writeFile(filepath.Join(dir, "intent.json"), b) != nil || syncDir(dir) != nil {
		return ErrCustody
	}
	f, err := os.OpenFile(filepath.Join(dir, "result.bundle"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return ErrCustody
	}
	n, err := io.Copy(f, io.LimitReader(&contextReader{ctx, src}, r.Size+1))
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil || n != r.Size || VerifyBundle(ctx, filepath.Join(dir, "result.bundle"), r) != nil {
		return ErrCustody
	}
	if writeFile(filepath.Join(dir, "receipt.json"), b) != nil || syncDir(dir) != nil {
		return ErrCustody
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
func readRegular(path string, limit int64) ([]byte, error) {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > limit {
		return nil, ErrCustody
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrCustody
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, ErrCustody
	}
	return b, nil
}
func (s *Filesystem) Read(ctx context.Context, key string) (Receipt, error) {
	var r Receipt
	dir := s.keyPath(key)
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return r, os.ErrNotExist
	}
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return r, ErrCustody
	}
	b, err := readRegular(filepath.Join(dir, "receipt.json"), 8192)
	if err != nil || json.Unmarshal(b, &r) != nil || r.Validate() != nil || r.Key != key {
		return Receipt{}, ErrCustody
	}
	canonical, _ := json.Marshal(r)
	intent, e := readRegular(filepath.Join(dir, "intent.json"), 8192)
	if e != nil || string(b) != string(canonical) || string(b) != string(intent) || VerifyBundle(ctx, filepath.Join(dir, "result.bundle"), r) != nil {
		return Receipt{}, ErrCustody
	}
	return r, nil
}

// VerifyBundle proves digest, length, complete base/result objects, ancestry and
// importability with no alternates or prerequisite repository. Git diagnostics
// and artifact bytes never enter errors. Helpers inherit no credentials/config.
func VerifyBundle(ctx context.Context, path string, r Receipt) error {
	if r.Validate() != nil {
		return ErrCustody
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() != r.Size {
		return ErrCustody
	}
	f, err := os.Open(path)
	if err != nil {
		return ErrCustody
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return ErrCustody
	}
	return verifyReader(ctx, f, r)
}

// Verification uses only a private snapshot, never checkout, fetch, hooks,
// repository configuration or refs supplied by a peer.
func verifyReader(ctx context.Context, src io.Reader, r Receipt) error {
	if r.Validate() != nil {
		return ErrCustody
	}
	scratch, err := os.MkdirTemp("", "custody-verify-")
	if err != nil {
		return ErrCustody
	}
	defer os.RemoveAll(scratch)
	dst, err := os.OpenFile(filepath.Join(scratch, "input.bundle"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return ErrCustody
	}
	h := sha256.New()
	n, e := io.Copy(io.MultiWriter(dst, h), io.LimitReader(&contextReader{ctx, src}, r.Size+1))
	ce := dst.Close()
	if e != nil || ce != nil || n != r.Size || hex.EncodeToString(h.Sum(nil)) != r.SHA256 {
		return ErrCustody
	}
	if validateBundleHeader(filepath.Join(scratch, "input.bundle"), r) != nil {
		return ErrCustody
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	repo := filepath.Join(scratch, "repo.git")
	git := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "protocol.allow=never", "-c", "core.useReplaceRefs=false", "--git-dir=" + repo}, args...)...)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "HOME=" + scratch, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_SYSTEM=" + os.DevNull, "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0"}
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		cmd.WaitDelay = time.Second
		return cmd.Run()
	}
	format := "sha1"
	if len(r.Base) == 64 {
		format = "sha256"
	}
	if git("init", "--bare", "--quiet", "--template=", "--object-format="+format, repo) != nil {
		return ErrCustody
	}
	bundle := filepath.Join(scratch, "input.bundle")
	for _, args := range [][]string{
		{"bundle", "verify", bundle},
		{"bundle", "unbundle", bundle},
		{"cat-file", "-e", r.Base + "^{commit}"},
		{"cat-file", "-e", r.Result + "^{commit}"},
		{"merge-base", "--is-ancestor", r.Base, r.Result},
		{"fsck", "--full", "--strict", "--no-reflogs", r.Base, r.Result},
	} {
		if git(args...) != nil {
			return ErrCustody
		}
	}
	return nil
}

// Native exports have exactly one branch tip and no prerequisites. Reject all
// extra headers/refs before Git sees them, including traversal and configuration
// namespace attempts. Base objects must be included, never fetched externally.
func validateBundleHeader(path string, r Receipt) error {
	f, err := os.Open(path)
	if err != nil {
		return ErrCustody
	}
	defer f.Close()
	scan := bufio.NewScanner(io.LimitReader(f, 8193))
	scan.Buffer(make([]byte, 4096), 8192)
	if !scan.Scan() {
		return ErrCustody
	}
	version := scan.Text()
	if version != "# v2 git bundle" && version != "# v3 git bundle" {
		return ErrCustody
	}
	if !scan.Scan() {
		return ErrCustody
	}
	line := scan.Text()
	if version == "# v3 git bundle" {
		format := "sha1"
		if len(r.Base) == 64 {
			format = "sha256"
		}
		if line != "@object-format="+format || !scan.Scan() {
			return ErrCustody
		}
		line = scan.Text()
	}
	parts := strings.Split(line, " ")
	if len(parts) != 2 || parts[0] != r.Result || !safeBundleRef(parts[1]) || !scan.Scan() || scan.Text() != "" {
		return ErrCustody
	}
	return nil
}
func safeBundleRef(ref string) bool {
	// W1 permits a 256-byte branch suffix, excluding the refs/heads/ prefix.
	if !strings.HasPrefix(ref, "refs/heads/") || len(ref) > len("refs/heads/")+256 || strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
		for _, c := range part {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.", c)) {
				return false
			}
		}
	}
	return true
}
