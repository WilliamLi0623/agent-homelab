package repositorysource

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// No loose-unpack or maintenance path is allowed: exactly one complete pack and
// its index may exist. The OS limits were already installed before fetch/index.
func (r *Resolver) verifyResourcePack(ctx context.Context, scratch string, source Source, repo string, pin Pin) error {
	objects := filepath.Join(repo, "objects")
	entries, err := os.ReadDir(objects)
	if err != nil || len(entries) != 2 {
		return errResource
	}
	for _, entry := range entries {
		if !entry.IsDir() || (entry.Name() != "info" && entry.Name() != "pack") {
			return errResource
		}
	}
	info, err := os.ReadDir(filepath.Join(objects, "info"))
	if err != nil || len(info) != 0 {
		return errResource
	}
	packRoot := filepath.Join(objects, "pack")
	files, err := os.ReadDir(packRoot)
	if err != nil || len(files) != 2 {
		return errResource
	}
	pack := ""
	index := ""
	for _, file := range files {
		name := file.Name()
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		oid := strings.TrimPrefix(stem, "pack-")
		if !strings.HasPrefix(stem, "pack-") || len(oid) != len(pin.CommitSHA) || !fullSHA(oid) || !resourceRegular(filepath.Join(packRoot, name)) {
			return errResource
		}
		switch ext {
		case ".pack":
			pack = filepath.Join(packRoot, name)
		case ".idx":
			index = filepath.Join(packRoot, name)
		default:
			return errResource
		}
	}
	if pack == "" || index == "" || strings.TrimSuffix(pack, ".pack") != strings.TrimSuffix(index, ".idx") {
		return errResource
	}
	file, err := os.Open(pack)
	if err != nil {
		return errResource
	}
	err = inspectPack(ctx, file, pin, r.policy.Limits)
	file.Close()
	if err != nil {
		return errResource
	}
	if _, err := r.run(ctx, scratch, source, repo, "index-pack", "--verify", "--strict", "--max-input-size="+strconv.FormatInt(r.policy.Limits.MaxPackBytes, 10), pack); err != nil {
		return resourceCause(err)
	}
	if _, err := r.run(ctx, scratch, source, repo, "fsck", "--full", "--strict", "--no-reflogs", pin.CommitSHA); err != nil {
		return resourceCause(err)
	}
	return nil
}

type resourceSink struct {
	writer io.Writer
	cancel context.CancelFunc
	bytes  int64
	limit  int64
}

func (w *resourceSink) Write(data []byte) (int, error) {
	w.bytes += int64(len(data))
	if w.bytes > w.limit {
		w.cancel()
		return 0, errResource
	}
	n, err := w.writer.Write(data)
	if err != nil {
		w.cancel()
	}
	return n, err
}

type checkoutBudget struct {
	limits     ResourceLimits
	pending    []byte
	entries    uint32
	size       int64
	blobs      []checkoutBlob
	attributes bool
}

type checkoutBlob struct {
	path, oid, mode string
	size            int64
}

func (w *checkoutBudget) Write(data []byte) (int, error) {
	length := len(data)
	for len(data) > 0 {
		end := bytes.IndexByte(data, 0)
		part := data
		if end >= 0 {
			part = data[:end]
		}
		if len(w.pending)+len(part) > 8192 {
			return 0, errResource
		}
		w.pending = append(w.pending, part...)
		if end < 0 {
			break
		}
		if err := w.record(w.pending); err != nil {
			return 0, err
		}
		w.pending = w.pending[:0]
		data = data[end+1:]
	}
	return length, nil
}
func (w *checkoutBudget) record(record []byte) error {
	w.entries++
	if w.entries > w.limits.MaxObjects {
		return errResource
	}
	header, path, ok := bytes.Cut(record, []byte{'\t'})
	if !ok || len(path) == 0 {
		return errResource
	}
	fields := strings.Fields(string(header))
	if len(fields) != 4 {
		return errResource
	}
	switch fields[1] {
	case "blob":
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil || size < 0 || size > w.limits.MaxPackBytes || size > w.limits.MaxCheckoutBytes-w.size {
			return errResource
		}
		w.size += size
		if (fields[0] != "100644" && fields[0] != "100755" && fields[0] != "120000") || !fullSHA(fields[2]) {
			return errResource
		}
		w.blobs = append(w.blobs, checkoutBlob{string(path), fields[2], fields[0], size})
		if fields[0] != "120000" && filepath.Base(string(path)) == ".gitattributes" {
			w.attributes = true
		}
	case "tree", "commit":
		if fields[3] != "-" {
			return errResource
		}
	default:
		return errResource
	}
	return nil
}
func (r *Resolver) verifyCheckoutBudget(ctx context.Context, scratch string, source Source, repo string, pin Pin) (bool, error) {
	output := &checkoutBudget{limits: r.policy.Limits}
	if _, err := r.runTo(ctx, scratch, source, repo, output, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", pin.CommitSHA); err != nil {
		return false, resourceCause(err)
	}
	if len(output.pending) != 0 {
		return false, errResource
	}
	if !output.attributes {
		return output.attributes, nil
	}
	// Count Git's actual checkout representation without writing an expanded
	// worktree. Pin attribute lookup to the same tree used by checkout, including
	// nested attributes. Unsupported Git versions fail closed (Git >= 2.41).
	// Keep the existing raw-object bounds as well as these materialized bounds.
	if _, err := r.materializedSizes(ctx, scratch, source, repo, pin, output.blobs, forcePerFileConversion.Load()); err != nil {
		return false, err
	}
	return output.attributes, nil
}

// forcePerFileConversion is a test seam that selects the reference path:
// one attribute-pinned cat-file --filters per blob.
var forcePerFileConversion atomic.Bool

// conversionAttributes is the complete set of attributes Git's checkout
// conversion reads (convert.c): crlf, ident, filter, eol, text and
// working-tree-encoding. With all of them unspecified, and the isolated
// configuration this package installs (no core.autocrlf, no filter drivers),
// Git writes the blob's raw bytes, so its materialized size is its raw size.
var conversionAttributes = [...]string{"crlf", "ident", "filter", "eol", "text", "working-tree-encoding"}

// materializedSizes returns each blob's checkout size and enforces the
// per-file and total budgets. Blobs with any conversion attribute that is not
// "unspecified" (set, unset or a value, including through a macro) are
// measured exactly as before, by an attribute-pinned cat-file --filters.
// Only blobs that one attribute-pinned check-attr proves untouched are
// counted at their raw size. Any doubt about that proof (command failure,
// unexpected output) measures every blob per file, as the reference does.
func (r *Resolver) materializedSizes(ctx context.Context, scratch string, source Source, repo string, pin Pin, blobs []checkoutBlob, perFile bool) ([]int64, error) {
	convert := make([]bool, len(blobs))
	for i := range convert {
		convert[i] = true
	}
	if !perFile {
		r.unconvertedBlobs(ctx, scratch, source, repo, pin, blobs, convert)
	}
	sizes := make([]int64, 0, len(blobs))
	materialized := &checkoutContentBudget{limits: r.policy.Limits}
	for i, blob := range blobs {
		materialized.fileSize = 0
		// Git does not apply content conversions to symlink targets, and an
		// unattributed blob is written unchanged: count raw bytes.
		if blob.mode == "120000" || !convert[i] {
			if blob.size > materialized.limits.MaxCheckoutBytes-materialized.size || blob.size > materialized.limits.MaxPackBytes {
				return nil, errResource
			}
			materialized.size += blob.size
			sizes = append(sizes, blob.size)
			continue
		}
		before := materialized.size
		if _, err := r.runToLimit(ctx, scratch, source, repo, materialized, r.policy.Limits.MaxCheckoutBytes, nil, "--attr-source="+pin.CommitSHA, "cat-file", "--filters", "--path="+blob.path, blob.oid); err != nil {
			return nil, resourceCause(err)
		}
		sizes = append(sizes, materialized.size-before)
	}
	return sizes, nil
}

// unconvertedBlobs clears convert[i] only for regular blobs whose every
// conversion attribute check-attr reports as "unspecified", for the exact
// path, in the exact order requested. It never sets an entry.
func (r *Resolver) unconvertedBlobs(ctx context.Context, scratch string, source Source, repo string, pin Pin, blobs []checkoutBlob, convert []bool) {
	var input bytes.Buffer
	scan := &attributeScan{}
	for i, blob := range blobs {
		if blob.mode == "120000" {
			continue
		}
		input.WriteString(blob.path)
		input.WriteByte(0)
		scan.paths = append(scan.paths, blob.path)
		scan.index = append(scan.index, i)
	}
	if len(scan.paths) == 0 {
		return
	}
	scan.converts = make([]bool, len(scan.paths))
	args := append([]string{"--attr-source=" + pin.CommitSHA, "check-attr", "-z", "--stdin"}, conversionAttributes[:]...)
	limit := int64(input.Len())*int64(len(conversionAttributes)) + int64(len(scan.paths))*int64(len(conversionAttributes))*64
	if _, err := r.runToLimit(ctx, scratch, source, repo, scan, limit, &input, args...); err != nil || !scan.complete() {
		return
	}
	for k, i := range scan.index {
		if !scan.converts[k] {
			convert[i] = false
		}
	}
}

// attributeScan parses check-attr -z output: path NUL attribute NUL value NUL,
// for every path in input order and every attribute in request order.
type attributeScan struct {
	paths    []string
	index    []int
	converts []bool
	pending  []byte
	path     int
	attr     int
	field    int
	broken   bool
}

func (s *attributeScan) Write(data []byte) (int, error) {
	length := len(data)
	for len(data) > 0 && !s.broken {
		end := bytes.IndexByte(data, 0)
		part := data
		if end >= 0 {
			part = data[:end]
		}
		if len(s.pending)+len(part) > 16384 {
			s.broken = true
			break
		}
		s.pending = append(s.pending, part...)
		if end < 0 {
			break
		}
		s.token(string(s.pending))
		s.pending = s.pending[:0]
		data = data[end+1:]
	}
	if s.broken {
		return 0, errResource
	}
	return length, nil
}
func (s *attributeScan) token(value string) {
	if s.path >= len(s.paths) {
		s.broken = true
		return
	}
	switch s.field {
	case 0:
		s.broken = value != s.paths[s.path]
	case 1:
		s.broken = value != conversionAttributes[s.attr]
	case 2:
		if value != "unspecified" {
			s.converts[s.path] = true
		}
		s.attr++
		if s.attr == len(conversionAttributes) {
			s.attr = 0
			s.path++
		}
	}
	s.field = (s.field + 1) % 3
}
func (s *attributeScan) complete() bool {
	return !s.broken && s.path == len(s.paths) && s.attr == 0 && s.field == 0 && len(s.pending) == 0
}

type checkoutContentBudget struct {
	limits         ResourceLimits
	size, fileSize int64
}

func (w *checkoutContentBudget) Write(data []byte) (int, error) {
	size := int64(len(data))
	if size > w.limits.MaxCheckoutBytes-w.size || size > w.limits.MaxPackBytes-w.fileSize {
		return 0, errResource
	}
	w.size += size
	w.fileSize += size
	return len(data), nil
}
