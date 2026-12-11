package repositorysource

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	materialized := &checkoutContentBudget{limits: r.policy.Limits}
	for _, blob := range output.blobs {
		materialized.fileSize = 0
		if blob.mode == "120000" {
			// Git does not apply content conversions to symlink targets.
			if blob.size > materialized.limits.MaxCheckoutBytes-materialized.size {
				return false, errResource
			}
			materialized.size += blob.size
			continue
		}
		if _, err := r.runToLimit(ctx, scratch, source, repo, materialized, r.policy.Limits.MaxCheckoutBytes, "--attr-source="+pin.CommitSHA, "cat-file", "--filters", "--path="+blob.path, blob.oid); err != nil {
			return false, resourceCause(err)
		}
	}
	return output.attributes, nil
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
