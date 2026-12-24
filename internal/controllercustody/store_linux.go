//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	// limits bound inspection; a key-scoped view replaces its bundle bounds
	// with the ones recorded for that key. admission is the configured quota.
	limits    Limits
	admission Limits
	// Deterministic fsync cuts for tests, never deployment configuration.
	fault func(string) error
	// Injected read failures during bundle inspection, tests only.
	readFault func() error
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
	return &Store{root: root, gitBinary: gitBinary, owner: ownerUID, identity: identity, limits: l, admission: l}, nil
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
	dir, err := s.openOrReserve(root, key)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	defer dir.Close()
	canonical, _ := json.Marshal(receipt)
	if err := s.ensureIntent(dir, canonical); err != nil {
		return Receipt{}, err
	}
	ks, err := s.keyStore(dir, true)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	hasBundle, err := existsAt(dir, "artifact.bundle")
	if err != nil {
		return Receipt{}, ErrCustody
	}
	if !hasBundle {
		// Only the intent and unverified transfer bytes may precede the bundle.
		if only, e := onlyEntries(dir, "intent.json", "limits.json", "artifact.bundle.pending"); e != nil || !only {
			return Receipt{}, ErrCustody
		}
		complete, err := ks.resumablePending(ctx, dir, sealed.Artifact)
		if err != nil {
			return Receipt{}, err
		}
		if !complete {
			if err := ks.transfer(ctx, dir, sealed.Artifact, src); err != nil {
				return Receipt{}, err
			}
		}
		file, e := openFileAt(dir, "artifact.bundle.pending", s.owner, false)
		if e != nil {
			return Receipt{}, ErrCustody
		}
		e = s.sync(file, "artifact.bundle:file_synced")
		file.Close()
		if e != nil || renameExclusive(dir, "artifact.bundle.pending", "artifact.bundle") != nil || s.sync(dir, "artifact.bundle:dir_synced") != nil {
			return Receipt{}, ErrCustody
		}
	}
	// Inspection, import, publication and the receipt follow the same path as
	// recovery, and success requires the full independent local readback.
	// Verified custody is read back, never replaced.
	return s.readLocked(ctx, root, dir, spec, binding, sealed.Revision, true)
}

// openOrReserve opens the existing key of this result (already charged) or
// reserves a new one under the quota.
func (s *Store) openOrReserve(root *os.File, key string) (*os.File, error) {
	dir, err := openDirAt(root, key, s.owner)
	if err == nil {
		return dir, nil
	}
	if !errors.Is(err, os.ErrNotExist) || s.reserve(root, key) != nil {
		return nil, ErrCustody
	}
	return openDirAt(root, key, s.owner)
}

// ensureIntent requires a published intent byte-equal to this result's
// canonical receipt, publishing it when the key holds no published intent. An
// unpublished intent.json.pending (crash before its rename) is discarded first:
// it never was durable evidence and is rewritten from the same receipt.
func (s *Store) ensureIntent(dir *os.File, canonical []byte) error {
	intent, err := readAt(dir, "intent.json", s.owner, workerprotocol.MaxMetadata)
	if err == nil {
		if !bytes.Equal(intent, canonical) {
			return ErrCustody
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return ErrCustody
	}
	if only, e := onlyEntries(dir, "intent.json.pending"); e != nil || !only {
		return ErrCustody
	}
	if err := s.discardFile(dir, "intent.json.pending", "intent.json:discard_dir_synced"); err != nil {
		return ErrCustody
	}
	return s.publishBytes(dir, "intent.json", canonical)
}

// resumablePending classifies leftover transfer bytes. Bytes matching the
// sealed size and digest are kept (they need no second transfer); any other
// bytes were never verified and are discarded durably before a new transfer.
func (s *Store) resumablePending(ctx context.Context, dir *os.File, a workerprotocol.Artifact) (bool, error) {
	switch err := s.checkBundle(ctx, dir, "artifact.bundle.pending", a); {
	case err == nil, errors.Is(err, ErrResultInvalid):
		// Terminal classification happens after publication, from the same bytes.
		return true, nil
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case errors.Is(err, errBundleMismatch):
		if s.discardFile(dir, "artifact.bundle.pending", "artifact.bundle:discard_dir_synced") != nil {
			return false, ErrCustody
		}
		return false, nil
	default:
		return false, ErrCustody
	}
}

// transfer writes exactly the sealed bytes into artifact.bundle.pending. On
// any failure the unverified bytes stay staged for the next attempt to discard.
func (s *Store) transfer(ctx context.Context, dir *os.File, a workerprotocol.Artifact, src io.Reader) error {
	bundle, err := openFileAt(dir, "artifact.bundle.pending", s.owner, true)
	if err != nil {
		return ErrCustody
	}
	digestWriter := sha256.New()
	n, err := copyTransfer(ctx, io.MultiWriter(bundle, digestWriter), src, a.Size)
	if err != nil || n != a.Size || hex.EncodeToString(digestWriter.Sum(nil)) != a.SHA256 {
		err = ErrCustody
	}
	ce := bundle.Close()
	if err != nil || ce != nil {
		return ErrCustody
	}
	return nil
}

var errBundleMismatch = errors.New("bundle bytes do not match the sealed digest")

// checkBundle returns nil for verified bytes, errBundleMismatch for bytes that
// are not the sealed result, ErrResultInvalid for sealed bytes that fail
// inspection, os.ErrNotExist for a missing file and ErrCustody otherwise
// (including any deadline, so a timeout never yields a terminal verdict).
func (s *Store) checkBundle(ctx context.Context, dir *os.File, name string, a workerprotocol.Artifact) error {
	f, err := openFileAt(dir, name, s.owner, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return os.ErrNotExist
		}
		return ErrCustody
	}
	defer f.Close()
	match, err := bundleDigestMatches(ctx, f, a)
	if err != nil {
		return ErrCustody
	}
	if !match {
		return errBundleMismatch
	}
	source := &trackedSource{f: f, fault: s.readFault}
	if inspectBundleStructure(ctx, source, a, s.limits) != nil {
		// Only the bytes and the limits recorded with the result decide the
		// verdict: a deadline or any read failure is retryable, never terminal.
		if ctx.Err() != nil || source.failed {
			return ErrCustody
		}
		return ErrResultInvalid
	}
	return nil
}

// recordedLimits is stored with each result at its first intent. Inspection of
// that result always uses these bounds, so its verdict never changes when the
// configured limits change later; new limits apply to new results.
type recordedLimits struct {
	Version          int    `json:"version"`
	MaxExpandedBytes int64  `json:"max_expanded_bytes"`
	MaxObjects       uint32 `json:"max_objects"`
}

// Package ceilings, enforced by limitsFor; used to read back custody settled
// by a version that did not record its limits (it was verified then).
const ceilingExpandedBytes, ceilingObjects = int64(1 << 30), uint32(1 << 20)

var invalidMarker = []byte(`{"reason":"result_invalid","version":1}`)

func (s *Store) scoped(maxExpanded int64, maxObjects uint32) *Store {
	scoped := *s
	scoped.limits.MaxExpandedBytes, scoped.limits.MaxObjects = maxExpanded, maxObjects
	return &scoped
}

// keyStore returns the store view whose inspection limits are those recorded
// with this key. During recovery or retention of an unsettled key that has a
// published intent but no recorded limits (crash between the two, or a key
// written by an earlier version), the current limits are recorded first.
func (s *Store) keyStore(dir *os.File, recover bool) (*Store, error) {
	data, err := readAt(dir, "limits.json", s.owner, workerprotocol.MaxMetadata)
	if err == nil {
		var rec recordedLimits
		canonical := []byte(nil)
		if json.Unmarshal(data, &rec) == nil {
			canonical, _ = json.Marshal(rec)
		}
		if !bytes.Equal(canonical, data) || rec.Version != 1 || rec.MaxExpandedBytes < 1 || rec.MaxExpandedBytes > ceilingExpandedBytes || rec.MaxObjects < 1 || rec.MaxObjects > ceilingObjects {
			return nil, ErrCustody
		}
		return s.scoped(rec.MaxExpandedBytes, rec.MaxObjects), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, ErrCustody
	}
	settled, err := existsAt(dir, "receipt.json")
	if err != nil {
		return nil, ErrCustody
	}
	if settled {
		return s.scoped(ceilingExpandedBytes, ceilingObjects), nil
	}
	hasIntent, err := existsAt(dir, "intent.json")
	if err != nil {
		return nil, ErrCustody
	}
	if !hasIntent || !recover {
		return s, nil
	}
	record, _ := json.Marshal(recordedLimits{Version: 1, MaxExpandedBytes: s.limits.MaxExpandedBytes, MaxObjects: s.limits.MaxObjects})
	if s.discardFile(dir, "limits.json.pending", "limits.json:discard_dir_synced") != nil || s.publishBytes(dir, "limits.json", record) != nil {
		return nil, ErrCustody
	}
	return s.scoped(s.limits.MaxExpandedBytes, s.limits.MaxObjects), nil
}

// recordInvalid makes the terminal verdict durable. The key then counts as
// settled (actual bytes) instead of holding a live worst-case reservation. The
// digest-matching bundle is kept for diagnostics; nothing is deleted.
func (s *Store) recordInvalid(dir *os.File) error {
	if s.discardFile(dir, "invalid.json.pending", "invalid.json:discard_dir_synced") != nil || s.publishBytes(dir, "invalid.json", invalidMarker) != nil {
		return ErrCustody
	}
	return nil
}

// verifyInvalidBundle confirms read-only that a retained bundle carrying
// invalid.json still fails either structural inspection or Git semantic
// verification. Any I/O error, timeout, or valid bundle yields ErrCustody.
func (s *Store) verifyInvalidBundle(ctx context.Context, dir *os.File, a workerprotocol.Artifact) error {
	if err := s.checkBundle(ctx, dir, "artifact.bundle", a); err != nil {
		return err
	}
	f, err := openFileAt(dir, "artifact.bundle", s.owner, false)
	if err != nil {
		return ErrCustody
	}
	defer f.Close()
	if err := VerifyBundleFile(ctx, s.gitBinary, f, a, s.limits); errors.Is(err, ErrResultInvalid) {
		return ErrResultInvalid
	}
	return ErrCustody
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
	ks, err := s.keyStore(dir, recover)
	if err != nil {
		return Receipt{}, ErrCustody
	}
	return ks.readKey(ctx, root, dir, spec, binding, revision, recover)
}
func (s *Store) readKey(ctx context.Context, root, dir *os.File, spec workerprotocol.Spec, binding workerprotocol.Binding, revision int64, recover bool) (Receipt, error) {
	intent, err := readAt(dir, "intent.json", s.owner, workerprotocol.MaxMetadata)
	if errors.Is(err, os.ErrNotExist) {
		// A reserved key without a published intent holds no evidence yet.
		if only, e := onlyEntries(dir, "intent.json.pending"); e == nil && only {
			return Receipt{}, ErrIncomplete
		}
		return Receipt{}, ErrCustody
	}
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
	invalid, err := readAt(dir, "invalid.json", s.owner, workerprotocol.MaxMetadata)
	if err == nil {
		// A recorded verdict is reported only while the same bytes still
		// produce it; anything else is corruption, not a verdict.
		if hasReceipt || !bytes.Equal(invalid, invalidMarker) || !errors.Is(s.verifyInvalidBundle(ctx, dir, receipt.Sealed.Artifact), ErrResultInvalid) {
			return Receipt{}, ErrCustody
		}
		return Receipt{}, ErrResultInvalid
	}
	if !errors.Is(err, os.ErrNotExist) {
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
		if !recover {
			return Receipt{}, ErrCustody
		}
		if only, e := onlyEntries(dir, "intent.json", "limits.json", "artifact.bundle.pending"); e != nil || !only {
			return Receipt{}, ErrCustody
		}
		switch e := s.checkBundle(ctx, dir, "artifact.bundle.pending", a); {
		case e == nil, errors.Is(e, ErrResultInvalid):
		case errors.Is(e, os.ErrNotExist), errors.Is(e, errBundleMismatch):
			// No sealed bytes are on disk; Retain may transfer them again.
			return Receipt{}, ErrIncomplete
		default:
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
	if e := s.checkBundle(ctx, dir, "artifact.bundle", a); e != nil {
		// A published bundle is never discarded: a digest mismatch is corruption.
		// Settled custody is never re-judged: it passed under these same limits.
		if !errors.Is(e, ErrResultInvalid) || hasReceipt {
			return Receipt{}, ErrCustody
		}
		if recover && s.recordInvalid(dir) != nil {
			return Receipt{}, ErrCustody
		}
		return Receipt{}, ErrResultInvalid
	}
	hasBare, err := existsAt(dir, "repo.git")
	if err != nil {
		return Receipt{}, ErrCustody
	}
	if !hasBare {
		if !recover || hasReceipt {
			return Receipt{}, ErrCustody
		}
		hasPending, e := existsAt(dir, "repo.pending")
		if e != nil {
			return Receipt{}, ErrCustody
		}
		if hasPending && s.verifyBare(ctx, dir, "repo.pending", "artifact.bundle", a, false) != nil {
			// Only unpublished staging may be rebuilt, using the inspected local
			// bundle above. Preserve and charge the interrupted tree first.
			if ctx.Err() != nil || s.setAsideInterruptedImport(root, dir, keyFor(receipt.SpecSHA256, revision)) != nil {
				return Receipt{}, ErrCustody
			}
			hasPending = false
		}
		if !hasPending {
			if err := s.importBare(ctx, dir, "repo.pending", "artifact.bundle", a); err != nil {
				if errors.Is(err, ErrResultInvalid) {
					if hasDir, e := existsAt(dir, "repo.pending"); e != nil || (hasDir && (s.removeTree(dir, "repo.pending") != nil || s.sync(dir, "invalid:discard_dir_synced") != nil)) || s.recordInvalid(dir) != nil {
						return Receipt{}, ErrCustody
					}
					return Receipt{}, ErrResultInvalid
				}
				return Receipt{}, ErrCustody
			}
		}
		if s.publishBare(dir, "repo.pending") != nil {
			return Receipt{}, ErrCustody
		}
	}
	if s.verifyBare(ctx, dir, "repo.git", "artifact.bundle", a, false) != nil {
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
			if e != nil {
				return Receipt{}, ErrCustody
			}
			if !bytes.Equal(data, intent) {
				// A publication torn by ENOSPC or a crash. It never became a
				// receipt, and the verified objects and intent above rebuild it.
				if s.discardFile(dir, "receipt.json.pending", "receipt.json:discard_dir_synced") != nil {
					return Receipt{}, ErrCustody
				}
				hasPending = false
			}
		}
		if hasPending {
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

// setAsideInterruptedImport clears repo.pending for a rebuild without ever
// taking more than one extra key per result. The first interrupted tree is
// preserved in the key's single archive slot (index 0, charged by its actual
// bytes once it holds the tree). Any later interrupted tree of the same key is
// removed: it is unpublished, unverified staging derived only from the key's
// retained, digest-verified bundle, so removing it loses no evidence. Archive
// slots with other indices (written by earlier versions) are left untouched.
// The root lock is held throughout; no worker or platform action is involved.
func (s *Store) setAsideInterruptedImport(root, dir *os.File, key string) error {
	pending, err := openDirAt(dir, "repo.pending", s.owner)
	if err != nil {
		return ErrCustody
	}
	pending.Close()
	name := digestBytes([]byte("controller-custody-interrupted-v1\x00" + key + "\x00" + strconv.FormatInt(0, 10)))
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
	defer archive.Close()
	entries, err := archive.ReadDir(2)
	if err != nil && err != io.EOF {
		return ErrCustody
	}
	if len(entries) == 1 && entries[0].Name() == "repo.pending" && entries[0].IsDir() {
		if s.removeTree(dir, "repo.pending") != nil {
			return ErrCustody
		}
		return s.sync(dir, "recover:discard_dir_synced")
	}
	if len(entries) != 0 || s.sync(root, "recover:reservation_dir_synced") != nil {
		return ErrCustody
	}
	if unix.Renameat2(int(dir.Fd()), "repo.pending", int(archive.Fd()), "repo.pending", unix.RENAME_NOREPLACE) != nil || s.sync(archive, "recover:archive_dir_synced") != nil {
		return ErrCustody
	}
	return s.sync(dir, "recover:source_dir_synced")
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
