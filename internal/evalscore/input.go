package evalscore

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Aggregate limits include physical newlines. A terminal newline does not add a
// blank row. Limits are independent of the size or correctness of the gold set.
const (
	MaxResultsBytes = 8 * 1024 * 1024
	MaxResultRows   = 4096
	MaxDatasetBytes = 8 * 1024 * 1024
	MaxDatasetRows  = 1024
	MaxLineBytes    = 1024 * 1024
	MaxErrors       = 128
	MaxErrorBytes   = 32 * 1024
	maxDepth        = 32
	maxCards        = 128
)

var errDuplicateKey = errors.New("duplicate JSON object key")
var errInputLimit = errors.New("input_limit: aggregate bytes, rows or line length exceeded")

// No path component may be a symlink. Parents must be trusted directories that
// are not concurrently renamed by another process (see SCORING.md).
func checkPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	volume := filepath.VolumeName(abs)
	current := volume + string(filepath.Separator)
	for _, part := range strings.Split(strings.TrimPrefix(abs, current), string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("symlink path component refused")
		}
	}
	return abs, nil
}
func openInput(path string) (*os.File, error) {
	abs, err := checkPath(path)
	if err != nil {
		return nil, err
	}
	before, err := os.Lstat(abs)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("input must be a regular file")
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, errors.New("input changed while opening")
	}
	if _, err := checkPath(abs); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// WriteOutput creates a new regular file exclusively; existing paths, including
// dangling symlinks, are never followed or truncated.
func WriteOutput(path string, payload []byte) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if _, err := checkPath(filepath.Dir(abs)); err != nil {
		return err
	}
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(payload)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

type inputBudget struct{ bytes, rows, maxBytes, maxRows int }

func readLines(path string, budget *inputBudget, visit func(int, []byte)) error {
	f, err := openInput(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Read at most the remaining budget plus one sentinel byte. ReadSlice bounds
	// the allocation for an individual physical line before JSON decoding.
	reader := bufio.NewReaderSize(io.LimitReader(f, int64(budget.maxBytes-budget.bytes)+1), MaxLineBytes+1)
	lineNo := 0
	for {
		line, err := reader.ReadSlice('\n')
		if len(line) > 0 {
			lineNo++
			budget.bytes += len(line)
			budget.rows++
			if len(line) > MaxLineBytes || budget.bytes > budget.maxBytes || budget.rows > budget.maxRows || err == bufio.ErrBufferFull {
				return errInputLimit
			}
			visit(lineNo, bytes.TrimSuffix(line, []byte("\n")))
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// Decode tokens rather than unmarshalling straight into a map: encoding/json's
// last-key-wins behavior would hide ambiguous answers and gold labels.
func strictObject(raw []byte) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON data")
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, errors.New("expected JSON object")
	}
	return obj, nil
}
func decodeValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("JSON nesting exceeds limit")
	}
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return nil, err
			}
			s, ok := key.(string)
			if !ok {
				return nil, errors.New("invalid key")
			}
			if _, exists := obj[s]; exists {
				return nil, errDuplicateKey
			}
			v, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[s] = v
		}
		_, err := dec.Token()
		return obj, err
	case '[':
		arr := []any{}
		for dec.More() {
			v, err := decodeValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		_, err := dec.Token()
		return arr, err
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter")
	}
}
