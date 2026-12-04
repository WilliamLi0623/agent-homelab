package controllercustody

import (
	"bufio"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"hash"
	"io"
	"os"
	"strings"
)

// inspectBundle checks exact bytes and a single expected ref before Git runs.
// It streams every packed entry and bounds both delta instructions and declared
// reconstructed object sizes. Git subsequently verifies delta semantics, object
// hashes, connectivity and ancestry. This is not a hard process-memory limit.
func inspectBundle(ctx context.Context, f *os.File, a workerprotocol.Artifact, l Limits) error {
	match, err := bundleDigestMatches(ctx, f, a)
	if err != nil || !match {
		return ErrCustody
	}
	return inspectBundleStructure(ctx, f, a, l)
}

// bundleSource is the read surface structure inspection needs.
type bundleSource interface {
	io.Reader
	io.Seeker
	io.ReaderAt
}

// trackedSource records whether any read of the underlying file failed, so a
// failed inspection can be told apart from bytes that are themselves invalid.
type trackedSource struct {
	f      *os.File
	fault  func() error
	failed bool
}

func (t *trackedSource) check(err error) error {
	if err != nil && err != io.EOF {
		t.failed = true
	}
	return err
}
func (t *trackedSource) injected() error {
	if t.fault != nil {
		if err := t.fault(); err != nil {
			t.failed = true
			return err
		}
	}
	return nil
}
func (t *trackedSource) Read(p []byte) (int, error) {
	if err := t.injected(); err != nil {
		return 0, err
	}
	n, err := t.f.Read(p)
	return n, t.check(err)
}
func (t *trackedSource) ReadAt(p []byte, off int64) (int, error) {
	if err := t.injected(); err != nil {
		return 0, err
	}
	n, err := t.f.ReadAt(p, off)
	return n, t.check(err)
}
func (t *trackedSource) Seek(off int64, whence int) (int64, error) {
	n, err := t.f.Seek(off, whence)
	return n, t.check(err)
}

// bundleDigestMatches reports whether f holds exactly the sealed size and
// SHA-256. A mismatch is (false, nil); a read error or deadline is an error.
func bundleDigestMatches(ctx context.Context, f *os.File, a workerprotocol.Artifact) (bool, error) {
	if !validArtifact(a) {
		return false, ErrCustody
	}
	st, err := f.Stat()
	if err != nil {
		return false, ErrCustody
	}
	if st.Size() != a.Size {
		return false, nil
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return false, ErrCustody
	}
	h := sha256.New()
	n, err := io.Copy(h, &checkedReader{ctx: ctx, r: io.LimitReader(f, a.Size+1)})
	if err != nil {
		return false, ErrCustody
	}
	return n == a.Size && hex.EncodeToString(h.Sum(nil)) == a.SHA256, nil
}

// inspectBundleStructure parses bytes already matched to the sealed digest.
// Apart from a deadline or read error its verdict depends only on those bytes.
func inspectBundleStructure(ctx context.Context, f bundleSource, a workerprotocol.Artifact, l Limits) error {
	if !validArtifact(a) {
		return ErrCustody
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ErrCustody
	}
	reader := bufio.NewReader(io.LimitReader(f, 8193))
	offset := int64(0)
	line := func() (string, error) {
		v, e := reader.ReadString('\n')
		offset += int64(len(v))
		if e != nil || offset > 8192 {
			return "", ErrCustody
		}
		return strings.TrimSuffix(v, "\n"), nil
	}
	version, err := line()
	if err != nil || (version != "# v2 git bundle" && version != "# v3 git bundle") {
		return ErrCustody
	}
	header, err := line()
	if err != nil {
		return ErrCustody
	}
	if version == "# v3 git bundle" {
		if header != "@object-format="+a.ObjectFormat {
			return ErrCustody
		}
		header, err = line()
		if err != nil {
			return ErrCustody
		}
	} else if a.ObjectFormat != "sha1" {
		return ErrCustody
	}
	if header != a.Result+" "+a.Ref {
		return ErrCustody
	}
	empty, err := line()
	if err != nil || empty != "" {
		return ErrCustody
	}
	hashSize := 20
	var packHash hash.Hash = sha1.New()
	if a.ObjectFormat == "sha256" {
		hashSize = 32
		packHash = sha256.New()
	}
	packSize := a.Size - offset - int64(hashSize)
	if packSize < 12 {
		return ErrCustody
	}
	pack := bufio.NewReader(io.TeeReader(io.NewSectionReader(f, offset, packSize), packHash))
	var headerBytes [12]byte
	if _, err := io.ReadFull(pack, headerBytes[:]); err != nil || string(headerBytes[:4]) != "PACK" {
		return ErrCustody
	}
	versionNumber := binary.BigEndian.Uint32(headerBytes[4:8])
	count := binary.BigEndian.Uint32(headerBytes[8:12])
	if (versionNumber != 2 && versionNumber != 3) || count == 0 || count > l.MaxObjects {
		return ErrCustody
	}
	expanded := int64(0)
	inflatedTotal := int64(0)
	for i := uint32(0); i < count; i++ {
		if ctx.Err() != nil {
			return ErrCustody
		}
		first, err := pack.ReadByte()
		if err != nil {
			return ErrCustody
		}
		kind := (first >> 4) & 7
		length := uint64(first & 15)
		shift := uint(4)
		for first&128 != 0 {
			first, err = pack.ReadByte()
			if err != nil || shift >= 63 || uint64(first&127) > (^uint64(0)>>shift) {
				return ErrCustody
			}
			length |= uint64(first&127) << shift
			shift += 7
		}
		if length > uint64(l.MaxExpandedBytes) {
			return ErrCustody
		}
		inflatedTotal += int64(length)
		if inflatedTotal > l.MaxExpandedBytes {
			return ErrCustody
		}
		if kind == 6 {
			for j := 0; ; j++ {
				b, e := pack.ReadByte()
				if e != nil || j > 9 {
					return ErrCustody
				}
				if b&128 == 0 {
					break
				}
			}
		} else if kind == 7 {
			if _, err := io.CopyN(io.Discard, pack, int64(hashSize)); err != nil {
				return ErrCustody
			}
		} else if kind < 1 || kind > 4 {
			return ErrCustody
		}
		inflated, err := zlib.NewReader(pack)
		if err != nil {
			return ErrCustody
		}
		content := bufio.NewReader(io.LimitReader(inflated, int64(length)+1))
		resultSize := length
		consumed := int64(0)
		if kind == 6 || kind == 7 {
			sourceSize, n, e := deltaSize(content)
			consumed += n
			if e != nil || sourceSize > uint64(l.MaxExpandedBytes) {
				inflated.Close()
				return ErrCustody
			}
			var n2 int64
			resultSize, n2, e = deltaSize(content)
			consumed += n2
			if e != nil || resultSize > uint64(l.MaxExpandedBytes) {
				inflated.Close()
				return ErrCustody
			}
		}
		read, e := io.Copy(io.Discard, &checkedReader{ctx: ctx, r: content})
		closeErr := inflated.Close()
		if e != nil || closeErr != nil || read+consumed != int64(length) {
			return ErrCustody
		}
		expanded += int64(resultSize)
		if expanded > l.MaxExpandedBytes {
			return ErrCustody
		}
	}
	if _, err := pack.ReadByte(); err != io.EOF {
		return ErrCustody
	}
	trailer := make([]byte, hashSize)
	if _, err := f.ReadAt(trailer, a.Size-int64(hashSize)); err != nil || !equalBytes(trailer, packHash.Sum(nil)) {
		return ErrCustody
	}
	return nil
}
func deltaSize(reader io.ByteReader) (uint64, int64, error) {
	var value uint64
	for n := int64(0); n < 9; n++ {
		b, e := reader.ReadByte()
		if e != nil {
			return 0, n, ErrCustody
		}
		value |= uint64(b&127) << uint(7*n)
		if b&128 == 0 {
			return value, n + 1, nil
		}
	}
	return 0, 9, ErrCustody
}
func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type checkedReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *checkedReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
