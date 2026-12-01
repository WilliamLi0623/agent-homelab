//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"strconv"
)

type Store struct {
	root      string
	gitBinary string
	owner     uint32
	identity  os.FileInfo
	limits    Limits
	// Deterministic fsync cuts for tests, never deployment configuration.
	fault func(string) error
}

func New(root, gitBinary string, ownerUID uint32, values ...Limits) (*Store, error) {
	l, err := limitsFor(values)
	if err != nil || !trustedGit(gitBinary) || ownerUID != uint32(os.Geteuid()) {
		return nil, ErrCustody
	}
	dir, err := openDirectory(root, ownerUID)
	if err != nil {
		return nil, ErrCustody
	}
	defer dir.Close()
	identity, err := dir.Stat()
	if err != nil {
		return nil, ErrCustody
	}
	return &Store{root: root, gitBinary: gitBinary, owner: ownerUID, identity: identity, limits: l}, nil
}
func keyFor(specSHA string, revision int64) string {
	return digestBytes([]byte("controller-custody-v1\x00" + specSHA + "\x00" + strconv.FormatInt(revision, 10)))
}
func requestKey(spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64) (string, string, error) {
	digest, err := spec.Digest()
	if err != nil || revision < 1 || revision > 2147483647 || !binding.MatchesSpec(spec) {
		return "", "", ErrCustody
	}
	return keyFor(digest, revision), digest, nil
}
func (s *Store) context(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if s == nil || ctx == nil {
		return nil, nil, ErrCustody
	}
	ctx, cancel := context.WithTimeout(ctx, s.limits.Timeout)
	return ctx, cancel, nil
}
func (s *Store) Retain(ctx context.Context, spec workerprotocol.Spec, binding workerprotocol.Binding, sealed workerprotocol.SealedResult, src io.Reader) (Receipt, error) {
	key, digest, err := requestKey(spec, binding, sealed.Revision)
	if err != nil || src == nil || sealed.ValidateFor(spec, sealRequestOf(binding, sealed.Revision, sealed)) != nil || !validArtifact(sealed.Artifact) {
		return Receipt{}, ErrCustody
	}
	receipt := Receipt{Version: 1, SpecSHA256: digest, Revision: sealed.Revision, Sealed: sealed}
	receipt.Reference = receipt.reference()
	ctx, cancel, err := s.context(ctx)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer cancel()
	root, err := s.locked(ctx)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer root.Close()
	if s.reserve(root, key) != nil {
		return Receipt{}, ErrCustody
	}
	dir, err := openDirAt(root, key, s.owner)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer dir.Close()
	canonical, _ := json.Marshal(receipt)
	if s.publishBytes(dir, "intent.json", canonical) != nil {
		return Receipt{}, ErrCustody
	}
	bundle, err := openFileAt(dir, "artifact.bundle.pending", s.owner, true)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	digestWriter := sha256.New()
	n, err := copyTransfer(ctx, io.MultiWriter(bundle, digestWriter), src, sealed.Artifact.Size)
	if err == nil && n == sealed.Artifact.Size && hex.EncodeToString(digestWriter.Sum(nil)) == sealed.Artifact.SHA256 {
		err = s.sync(bundle, "artifact.bundle:file_synced")
	} else {
		err = ErrCustody
	}
	ce := bundle.Close()
	if err != nil || ce != nil {
		return Receipt{}, ErrCustody
	}
	if renameExclusive(dir, "artifact.bundle.pending", "artifact.bundle") != nil || s.sync(dir, "artifact.bundle:dir_synced") != nil {
		return Receipt{}, ErrCustody
	}
	if s.inspect(ctx, dir, "artifact.bundle", sealed.Artifact) != nil || s.importBare(ctx, dir, "repo.pending", "artifact.bundle", sealed.Artifact) != nil {
		return Receipt{}, ErrCustody
	}
	if s.publishBare(dir, "repo.pending") != nil {
		return Receipt{}, ErrCustody
	}
	if s.publishBytes(dir, "receipt.json", canonical) != nil {
		return Receipt{}, ErrCustody
	}
	// Return only after the same independent local readback required of cleanup.
	return s.readLocked(ctx, root, dir, spec, binding, sealed.Revision, false)
}
func (s *Store) inspect(ctx context.Context, dir *os.File, name string, a workerprotocol.Artifact) error {
	f, err := openFileAt(dir, name, s.owner, false)
	if err != nil {
		return ErrCustody
	}
	defer f.Close()
	return inspectBundle(ctx, f, a, s.limits)
}
func (s *Store) publishBare(dir *os.File, name string) error {
	repo, err := openDirAt(dir, name, s.owner)
	if err != nil {
		return ErrCustody
	}
	err = s.checkBareTree(repo, name, false, true)
	repo.Close()
	if err != nil {
		return ErrCustody
	}
	if renameExclusive(dir, name, "repo.git") != nil {
		return ErrCustody
	}
	return s.sync(dir, "repo.git:dir_synced")
}
func (s *Store) Read(ctx context.Context, spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64) (Receipt, error) {
	return s.read(ctx, spec, binding, revision, false)
}
func (s *Store) Recover(ctx context.Context, spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64) (Receipt, error) {
	return s.read(ctx, spec, binding, revision, true)
}
func (s *Store) read(ctx context.Context, spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64, recover bool) (Receipt, error) {
	key, _, err := requestKey(spec, binding, revision)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	ctx, cancel, err := s.context(ctx)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer cancel()
	root, err := s.locked(ctx)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer root.Close()
	dir, err := openDirAt(root, key, s.owner)
	if err != nil {
		return Receipt{}, err
	}
	defer dir.Close()
	return s.readLocked(ctx, root, dir, spec, binding, revision, recover)
}
func (s *Store) readLocked(ctx context.Context, root, dir *os.File, spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64, recover bool) (Receipt, error) {
	intent, err := readAt(dir, "intent.json", s.owner, workerprotocol.MaxMetadata)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	var receipt Receipt
	if json.Unmarshal(intent, &receipt) != nil || receipt.ValidateFor(spec, binding, revision) != nil || !validArtifact(receipt.Sealed.Artifact) {
		return Receipt{}, ErrCustody
	}
	canonical, _ := json.Marshal(receipt)
	if !bytes.Equal(canonical, intent) {
		return Receipt{}, ErrCustody
	}
	hasReceipt, err := existsAt(dir, "receipt.json")
	if err != nil {
		return Receipt{}, ErrCustody
	}
	if hasReceipt {
		stored, e := readAt(dir, "receipt.json", s.owner, workerprotocol.MaxMetadata)
		if e != nil || !bytes.Equal(stored, intent) {
			return Receipt{}, ErrCustody
		}
	} else if !recover {
		return Receipt{}, ErrCustody
	}
	hasBundle, err := existsAt(dir, "artifact.bundle")
	if err != nil {
		return Receipt{}, ErrCustody
	}
	a := receipt.Sealed.Artifact
	if !hasBundle {
		if !recover || s.inspect(ctx, dir, "artifact.bundle.pending", a) != nil {
			return Receipt{}, ErrCustody
		}
		file, e := openFileAt(dir, "artifact.bundle.pending", s.owner, false)
		if e != nil {
			return Receipt{}, ErrCustody
		}
		e = s.sync(file, "recover:bundle_file_synced")
		file.Close()
		if e != nil || renameExclusive(dir, "artifact.bundle.pending", "artifact.bundle") != nil || s.sync(dir, "recover:bundle_dir_synced") != nil {
			return Receipt{}, ErrCustody
		}
	}
	if s.inspect(ctx, dir, "artifact.bundle", a) != nil {
		return Receipt{}, ErrCustody
	}
	hasBare, err := existsAt(dir, "repo.git")
	if err != nil {
		return Receipt{}, ErrCustody
	}
	if !hasBare {
		if !recover {
			return Receipt{}, ErrCustody
		}
		hasPending, e := existsAt(dir, "repo.pending")
		if e != nil {
			return Receipt{}, ErrCustody
		}
		if hasPending && s.verifyBare(ctx, dir, "repo.pending", "artifact.bundle", a) != nil {
			// Only unpublished staging may be rebuilt, using the inspected local
			// bundle above. Preserve and charge the interrupted tree first.
			if ctx.Err() != nil || s.preserveInterruptedImport(root, dir, keyFor(receipt.SpecSHA256, revision)) != nil {
				return Receipt{}, ErrCustody
			}
			hasPending = false
		}
		if !hasPending && s.importBare(ctx, dir, "repo.pending", "artifact.bundle", a) != nil {
			return Receipt{}, ErrCustody
		}
		if s.publishBare(dir, "repo.pending") != nil {
			return Receipt{}, ErrCustody
		}
	}
	if s.verifyBare(ctx, dir, "repo.git", "artifact.bundle", a) != nil {
		return Receipt{}, ErrCustody
	}
	// Re-establish durability after any acknowledgement/parent-directory sync cut.
	bundle, err := openFileAt(dir, "artifact.bundle", s.owner, false)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	err = s.sync(bundle, "read:bundle_file_synced")
	bundle.Close()
	if err != nil {
		return Receipt{}, ErrCustody
	}
	repo, err := openDirAt(dir, "repo.git", s.owner)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	err = s.checkBareTree(repo, "repo.git", false, true)
	repo.Close()
	if err != nil {
		return Receipt{}, ErrCustody
	}
	if !hasReceipt {
		hasPending, e := existsAt(dir, "receipt.json.pending")
		if e != nil {
			return Receipt{}, ErrCustody
		}
		if hasPending {
			data, e := readAt(dir, "receipt.json.pending", s.owner, workerprotocol.MaxMetadata)
			if e != nil || !bytes.Equal(data, intent) {
				return Receipt{}, ErrCustody
			}
			f, e := openFileAt(dir, "receipt.json.pending", s.owner, false)
			if e != nil {
				return Receipt{}, ErrCustody
			}
			e = s.sync(f, "recover:receipt_file_synced")
			f.Close()
			if e != nil || renameExclusive(dir, "receipt.json.pending", "receipt.json") != nil {
				return Receipt{}, ErrCustody
			}
		} else if s.publishBytes(dir, "receipt.json", intent) != nil {
			return Receipt{}, ErrCustody
		}
	}
	// Intent and receipt might have been visible before a previous fsync failed.
	for _, name := range []string{"intent.json", "receipt.json"} {
		f, e := openFileAt(dir, name, s.owner, false)
		if e != nil {
			return Receipt{}, ErrCustody
		}
		e = s.sync(f, "read:"+name+":file_synced")
		f.Close()
		if e != nil {
			return Receipt{}, ErrCustody
		}
	}
	if s.sync(dir, "read:key_dir_synced") != nil || s.sync(root, "read:root_dir_synced") != nil {
		return Receipt{}, ErrCustody
	}
	return receipt, nil
}

// Each interrupted import consumes a separate full reservation. Empty slots
// left by an interrupted move are reusable, occupied ones are never overwritten.
// The root lock is held throughout; no worker or platform action is involved.
func (s *Store) preserveInterruptedImport(root, dir *os.File, key string) error {
	pending, err := openDirAt(dir, "repo.pending", s.owner)
	if err != nil {
		return ErrCustody
	}
	pending.Close()
	for i := int64(0); i < s.limits.QuotaBytes/reservation(s.limits); i++ {
		name := digestBytes([]byte("controller-custody-interrupted-v1\x00" + key + "\x00" + strconv.FormatInt(i, 10)))
		exists, err := existsAt(root, name)
		if err != nil {
			return ErrCustody
		}
		if !exists {
			// reserve reads the directory; use a fresh offset for each census.
			census, err := openDirAt(root, ".", s.owner)
			if err != nil {
				return ErrCustody
			}
			err = s.reserve(census, name)
			census.Close()
			if err != nil {
				return ErrCustody
			}
		}
		archive, err := openDirAt(root, name, s.owner)
		if err != nil {
			return ErrCustody
		}
		entries, err := archive.ReadDir(2)
		if err != nil && err != io.EOF {
			archive.Close()
			return ErrCustody
		}
		if len(entries) == 1 && entries[0].Name() == "repo.pending" && entries[0].IsDir() {
			archive.Close()
			continue
		}
		if len(entries) != 0 || s.sync(root, "recover:reservation_dir_synced") != nil {
			archive.Close()
			return ErrCustody
		}
		err = unix.Renameat2(int(dir.Fd()), "repo.pending", int(archive.Fd()), "repo.pending", unix.RENAME_NOREPLACE)
		if err == nil {
			err = s.sync(archive, "recover:archive_dir_synced")
		}
		archive.Close()
		if err != nil {
			return ErrCustody
		}
		return s.sync(dir, "recover:source_dir_synced")
	}
	return ErrCustody
}

func (s *Store) OpenBundle(ctx context.Context, spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64) (io.ReadCloser, error) {
	key, _, err := requestKey(spec, binding, revision)
	if err != nil {
		return nil, ErrCustody
	}
	ctx, cancel, err := s.context(ctx)
	if err != nil {
		return nil, ErrCustody
	}
	defer cancel()
	root, err := s.locked(ctx)
	if err != nil {
		return nil, ErrCustody
	}
	defer root.Close()
	dir, err := openDirAt(root, key, s.owner)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if _, err := s.readLocked(ctx, root, dir, spec, binding, revision, false); err != nil {
		return nil, ErrCustody
	}
	return openFileAt(dir, "artifact.bundle", s.owner, false)
}
