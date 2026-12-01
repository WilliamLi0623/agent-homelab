package repositorysource

import (
	"bufio"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"io"
	"os"
)

// inspectPack independently bounds packed object count, inflated instructions,
// reconstructed object sizes and checksum. Git verifies object/delta semantics.
func inspectPack(ctx context.Context, f *os.File, pin Pin, l ResourceLimits) error {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > l.MaxPackBytes {
		return errResource
	}
	size := info.Size()
	hashSize := 20
	var packHash hash.Hash = sha1.New()
	if pin.ObjectFormat == "sha256" {
		hashSize = 32
		packHash = sha256.New()
	}
	packSize := size - int64(0) - int64(hashSize)
	if packSize < 12 {
		return errResource
	}
	pack := bufio.NewReader(io.TeeReader(io.NewSectionReader(f, int64(0), packSize), packHash))
	var headerBytes [12]byte
	if _, err := io.ReadFull(pack, headerBytes[:]); err != nil || string(headerBytes[:4]) != "PACK" {
		return errResource
	}
	versionNumber := binary.BigEndian.Uint32(headerBytes[4:8])
	count := binary.BigEndian.Uint32(headerBytes[8:12])
	if (versionNumber != 2 && versionNumber != 3) || count == 0 || count > l.MaxObjects {
		return errResource
	}
	expanded := int64(0)
	inflatedTotal := int64(0)
	for i := uint32(0); i < count; i++ {
		if ctx.Err() != nil {
			return errResource
		}
		first, err := pack.ReadByte()
		if err != nil {
			return errResource
		}
		kind := (first >> 4) & 7
		length := uint64(first & 15)
		shift := uint(4)
		for first&128 != 0 {
			first, err = pack.ReadByte()
			if err != nil || shift >= 63 || uint64(first&127) > (^uint64(0)>>shift) {
				return errResource
			}
			length |= uint64(first&127) << shift
			shift += 7
		}
		if length > uint64(l.MaxExpandedBytes) {
			return errResource
		}
		inflatedTotal += int64(length)
		if inflatedTotal > l.MaxExpandedBytes {
			return errResource
		}
		if kind == 6 {
			for j := 0; ; j++ {
				b, e := pack.ReadByte()
				if e != nil || j > 9 {
					return errResource
				}
				if b&128 == 0 {
					break
				}
			}
		} else if kind == 7 {
			if _, err := io.CopyN(io.Discard, pack, int64(hashSize)); err != nil {
				return errResource
			}
		} else if kind < 1 || kind > 4 {
			return errResource
		}
		inflated, err := zlib.NewReader(pack)
		if err != nil {
			return errResource
		}
		content := bufio.NewReader(io.LimitReader(inflated, int64(length)+1))
		resultSize := length
		consumed := int64(0)
		if kind == 6 || kind == 7 {
			sourceSize, n, e := deltaSize(content)
			consumed += n
			if e != nil || sourceSize > uint64(l.MaxExpandedBytes) {
				inflated.Close()
				return errResource
			}
			var n2 int64
			resultSize, n2, e = deltaSize(content)
			consumed += n2
			if e != nil || resultSize > uint64(l.MaxExpandedBytes) {
				inflated.Close()
				return errResource
			}
		}
		read, e := io.Copy(io.Discard, &resourceReader{ctx: ctx, r: content})
		closeErr := inflated.Close()
		if e != nil || closeErr != nil || read+consumed != int64(length) {
			return errResource
		}
		expanded += int64(resultSize)
		if expanded > l.MaxExpandedBytes {
			return errResource
		}
	}
	if _, err := pack.ReadByte(); err != io.EOF {
		return errResource
	}
	trailer := make([]byte, hashSize)
	if _, err := f.ReadAt(trailer, size-int64(hashSize)); err != nil || !equalBytes(trailer, packHash.Sum(nil)) {
		return errResource
	}
	return nil
}
func deltaSize(reader io.ByteReader) (uint64, int64, error) {
	var value uint64
	for n := int64(0); n < 9; n++ {
		b, e := reader.ReadByte()
		if e != nil {
			return 0, n, errResource
		}
		value |= uint64(b&127) << uint(7*n)
		if b&128 == 0 {
			return value, n + 1, nil
		}
	}
	return 0, 9, errResource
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

type resourceReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *resourceReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
