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
		return errResource
	}
	if _, err := r.run(ctx, scratch, source, repo, "fsck", "--full", "--strict", "--no-reflogs", pin.CommitSHA); err != nil {
		return errResource
	}
	return nil
}

type resourceSink struct {
	writer io.Writer
	cancel context.CancelFunc
	bytes  int64
}

func (w *resourceSink) Write(data []byte) (int, error) {
	w.bytes += int64(len(data))
	if w.bytes > 64<<20 {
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
	limits  ResourceLimits
	pending []byte
	entries uint32
	size    int64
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
	case "tree", "commit":
		if fields[3] != "-" {
			return errResource
		}
	default:
		return errResource
	}
	return nil
}
func (r *Resolver) verifyCheckoutBudget(ctx context.Context, scratch string, source Source, repo string, pin Pin) error {
	output := &checkoutBudget{limits: r.policy.Limits}
	if _, err := r.runTo(ctx, scratch, source, repo, output, "ls-tree", "-r", "-t", "-l", "-z", "--full-tree", pin.CommitSHA); err != nil || len(output.pending) != 0 {
		return errResource
	}
	return nil
}
