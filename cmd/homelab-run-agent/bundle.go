package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/resultcustody"
)

func bundleReceipt(r record, a artifact) resultcustody.Receipt {
	status := "done"
	if r.ExitCode != nil && *r.ExitCode != 0 {
		status = "failed"
	}
	return resultcustody.Seal(resultcustody.Receipt{Key: r.Request.CardID + ":attempt:" + strconv.FormatInt(r.Request.Attempt, 10) + ":collect",
		RequestHash: r.RequestHash, CardID: r.Request.CardID, Attempt: r.Request.Attempt, RunID: r.ID, Status: status,
		Base: r.Base, Result: r.ResultCommit, SHA256: a.SHA256, Size: a.Size})
}
func (s *Store) readBundle(r record) (resultcustody.Receipt, error) {
	var receipt resultcustody.Receipt
	path := filepath.Join(s.runDir(r.ID), "bundle.json")
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return receipt, errors.New("retained bundle unverified")
	}
	b, err := readBounded(path, 8192)
	if err != nil || json.Unmarshal(b, &receipt) != nil || receipt != bundleReceipt(r, artifact{SHA256: receipt.SHA256, Size: receipt.Size}) ||
		resultcustody.VerifyBundle(context.Background(), filepath.Join(s.runDir(r.ID), "result.bundle"), receipt) != nil {
		return receipt, errors.New("retained bundle unverified")
	}
	canonical, _ := json.Marshal(receipt)
	if !bytes.Equal(b, canonical) {
		return receipt, errors.New("retained bundle unverified")
	}
	return receipt, nil
}
func (s *Store) collectBundle(r record) (resultcustody.Receipt, error) {
	var receipt resultcustody.Receipt
	err := s.locked(func() error {
		if _, err := os.Lstat(filepath.Join(s.runDir(r.ID), "bundle.json")); err == nil {
			var e error
			receipt, e = s.readBundle(r)
			return e
		} else if !os.IsNotExist(err) {
			return err
		}
		if _, err := ValidateWorktree(r.Worktree, s.roots); err != nil {
			return err
		}
		bundle := filepath.Join(s.runDir(r.ID), "result.bundle")
		// An interrupted export remains held. Never overwrite an uncertain artifact.
		if _, err := os.Lstat(bundle); !os.IsNotExist(err) {
			return errors.New("bundle already exists without receipt")
		}
		if err := s.resultBundle(r, bundle); err != nil {
			return errors.New("bundle creation failed")
		}
		f, err := os.Open(bundle)
		if err != nil {
			return err
		}
		h := sha256.New()
		size, err := io.Copy(h, io.LimitReader(f, resultcustody.MaxBundleSize+1))
		f.Close()
		if err != nil || size > resultcustody.MaxBundleSize {
			return errors.New("bundle exceeds bound")
		}
		receipt = bundleReceipt(r, artifact{SHA256: hex.EncodeToString(h.Sum(nil)), Size: size})
		if resultcustody.VerifyBundle(context.Background(), bundle, receipt) != nil {
			return errors.New("bundle is not independently importable")
		}
		b, _ := json.Marshal(receipt)
		return atomicFile(filepath.Join(s.runDir(r.ID), "bundle.json"), b)
	})
	return receipt, err
}

type bundleWriter struct {
	w         io.Writer
	remaining int64
}

func (w *bundleWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > w.remaining {
		return 0, errors.New("bundle exceeds bound")
	}
	n, err := w.w.Write(b)
	w.remaining -= int64(n)
	return n, err
}
func writeBoundedBundle(repo, path, ref string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+repo, "bundle", "create", "-", ref)
	cmd.Env = repositoryGitEnvironment(os.Environ())
	cmd.Stdout = &bundleWriter{f, resultcustody.MaxBundleSize}
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err != nil {
		return err
	}
	return ce
}

// bundle is an explicit binary channel, capped at maxLine per request. It only
// reads a previously sealed export, pinned by digest; it cannot export paths or
// release leases. Production ForcedSSH does not expose this verb yet.
func (s *Store) bundleChunk(c Command) (string, error) {
	if c.Size < 1 || c.Size > maxLine || c.Offset < 0 || c.Offset > resultcustody.MaxBundleSize || !hashPattern.MatchString(c.Digest) {
		return "", errors.New("invalid bundle window")
	}
	r, err := s.read(c.RunID)
	if err != nil {
		return "", err
	}
	receipt, err := s.readBundle(r)
	if err != nil || receipt.SHA256 != c.Digest || c.Offset >= receipt.Size || int64(c.Size) > receipt.Size-c.Offset {
		return "", errors.New("invalid bundle window")
	}
	f, err := os.Open(filepath.Join(s.runDir(r.ID), "result.bundle"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	b := make([]byte, c.Size)
	_, err = f.ReadAt(b, c.Offset)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
