//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// failingAfter delivers n bytes and then fails like a dropped connection.
type failingAfter struct {
	r   io.Reader
	n   int
	err error
}

func (f *failingAfter) Read(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, f.err
	}
	if len(p) > f.n {
		p = p[:f.n]
	}
	n, err := f.r.Read(p)
	f.n -= n
	return n, err
}

// collectLike is the Controller's Collect sequence (internal/executor/k3s):
// Read, Recover unless Read reported absence, and a transfer through Retain
// only when custody reports absence. It counts transfers that started.
func collectLike(t *testing.T, s *Store, spec workerprotocol.Spec, binding workerprotocol.Binding, sealed workerprotocol.SealedResult, data []byte, transfers *atomic.Int32) (Receipt, error) {
	t.Helper()
	receipt, err := s.Read(context.Background(), spec, binding, sealed.Revision)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		receipt, err = s.Recover(context.Background(), spec, binding, sealed.Revision)
	}
	if errors.Is(err, os.ErrNotExist) {
		receipt, err = s.Retain(context.Background(), spec, binding, sealed, &transferCounter{reader: bytes.NewReader(data), transfers: transfers})
	}
	return receipt, err
}

func revisionFixture(sealed workerprotocol.SealedResult, revision int64) workerprotocol.SealedResult {
	sealed.Revision = revision
	sealed.TurnID = "turn-" + strconv.FormatInt(revision, 10)
	sealed.SealID = "seal-" + strconv.FormatInt(revision, 10)
	return sealed
}

func rootEntries(t *testing.T, s *Store) int {
	t.Helper()
	entries, err := os.ReadDir(s.root)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func assertRetainedBytes(t *testing.T, s *Store, binding workerprotocol.Binding, revision int64, data []byte) {
	t.Helper()
	retained, err := os.ReadFile(filepath.Join(s.root, keyFor(binding.SpecSHA256, revision), "artifact.bundle"))
	if err != nil || !bytes.Equal(retained, data) {
		t.Fatalf("retained bundle differs from the sealed bytes: %v", err)
	}
}

// P1 (audit finding 1, probe TestAudcusTransientTransferFailureIsRetryable):
// a transfer that fails part way leaves no verified bytes; the next Collect
// pass must resume custody of the same sealed result in the same key.
func TestInterruptedTransferIsResumedForTheSameResult(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	wrong := append([]byte(nil), data...)
	wrong[len(wrong)/2] ^= 0xff
	cases := map[string]io.Reader{
		"nothing":         &failingAfter{r: bytes.NewReader(data), n: 0, err: errors.New("connection reset")},
		"one-byte":        &failingAfter{r: bytes.NewReader(data), n: 1, err: errors.New("connection reset")},
		"half":            &failingAfter{r: bytes.NewReader(data), n: len(data) / 2, err: errors.New("connection reset")},
		"all-but-one":     &failingAfter{r: bytes.NewReader(data), n: len(data) - 1, err: errors.New("connection reset")},
		"short-eof":       bytes.NewReader(data[:len(data)/2]),
		"wrong-full-size": bytes.NewReader(wrong),
		"excess":          bytes.NewReader(append(append([]byte(nil), data...), 'x')),
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			s := fixtureStore(t, binary)
			if _, err := s.Retain(context.Background(), spec, binding, sealed, source); err == nil {
				t.Fatal("interrupted transfer accepted")
			}
			restarted, err := New(s.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := restarted.Read(context.Background(), spec, binding, 1); err == nil {
				t.Fatal("Read certified an interrupted transfer")
			}
			if _, err := restarted.Recover(context.Background(), spec, binding, 1); !errors.Is(err, ErrIncomplete) || !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("interrupted transfer not reported as retryable absence: %v", err)
			}
			var transfers atomic.Int32
			receipt, err := collectLike(t, restarted, spec, binding, sealed, data, &transfers)
			if err != nil || receipt.Sealed != sealed || transfers.Load() != 1 {
				t.Fatalf("custody not resumed: err=%v transfers=%d", err, transfers.Load())
			}
			assertRetainedBytes(t, restarted, binding, 1, data)
			if rootEntries(t, restarted) != 1 {
				t.Fatal("retry took another custody key")
			}
			if got, err := restarted.Read(context.Background(), spec, binding, 1); err != nil || got != receipt {
				t.Fatalf("resumed custody not independently readable: %v", err)
			}
			// A different sealed identity never reuses the interrupted key.
			changed := sealed
			changed.TurnID = "different-turn"
			fresh := fixtureStore(t, binary)
			if _, err := fresh.Retain(context.Background(), spec, binding, sealed, &failingAfter{r: bytes.NewReader(data), n: 1, err: errors.New("reset")}); err == nil {
				t.Fatal("interrupted transfer accepted")
			}
			var reads atomic.Int32
			if _, err := fresh.Retain(context.Background(), spec, binding, changed, countReader{bytes.NewReader(data), &reads}); err == nil || reads.Load() != 0 {
				t.Fatal("a different sealed identity reused an interrupted key")
			}
		})
	}
}

// P1 (probe TestAudcusCrashAfterReservationIsRecoverable) and every other
// persistence cut of a first Retain: after a restart the Collect sequence
// completes custody, transfers again only when no complete bytes are on disk,
// and never takes a second key.
func TestEveryRetainCutIsCollectableAfterRestart(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	probe := fixtureStore(t, binary)
	var stages []string
	seen := map[string]bool{}
	probe.fault = func(stage string) error {
		if !seen[stage] {
			seen[stage] = true
			stages = append(stages, stage)
		}
		return nil
	}
	if _, err := probe.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if !seen["key:dir_synced"] || !seen["artifact.bundle:file_synced"] || !seen["receipt.json:dir_synced"] {
		t.Fatalf("stage census incomplete: %v", stages)
	}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			s := fixtureStore(t, binary)
			s.fault = func(at string) error {
				if at == stage {
					return syscall.ENOSPC
				}
				return nil
			}
			if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
				t.Fatal("cut not reached")
			}
			restarted, err := New(s.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			var transfers atomic.Int32
			receipt, err := collectLike(t, restarted, spec, binding, sealed, data, &transfers)
			if err != nil || receipt.Sealed != sealed {
				t.Fatalf("cut at %s is not collectable: %v", stage, err)
			}
			early := stage == "key:dir_synced" || stage == "intent.json:file_synced" || stage == "intent.json:dir_synced" || stage == "limits.json:file_synced" || stage == "limits.json:dir_synced"
			if early && transfers.Load() != 1 || !early && transfers.Load() != 0 {
				t.Fatalf("transfers=%d after cut at %s", transfers.Load(), stage)
			}
			assertRetainedBytes(t, restarted, binding, 1, data)
			if rootEntries(t, restarted) != 1 {
				t.Fatal("cut recovery took another custody key")
			}
		})
	}
}

// Every persistence cut of a resumed Retain (after an interrupted transfer)
// is itself recoverable by the next Collect pass.
func TestEveryResumedRetainCutIsCollectableAfterRestart(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	interrupted := func(t *testing.T) *Store {
		s := fixtureStore(t, binary)
		if _, err := s.Retain(context.Background(), spec, binding, sealed, &failingAfter{r: bytes.NewReader(data), n: len(data) / 2, err: errors.New("reset")}); err == nil {
			t.Fatal("interrupted transfer accepted")
		}
		return s
	}
	probe := interrupted(t)
	var stages []string
	seen := map[string]bool{}
	probe.fault = func(stage string) error {
		if !seen[stage] {
			seen[stage] = true
			stages = append(stages, stage)
		}
		return nil
	}
	if _, err := probe.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if !seen["artifact.bundle:discard_dir_synced"] {
		t.Fatalf("resumed Retain did not discard the unverified bytes durably: %v", stages)
	}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			s := interrupted(t)
			s.fault = func(at string) error {
				if at == stage {
					return syscall.EIO
				}
				return nil
			}
			if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
				t.Fatal("cut not reached")
			}
			restarted, err := New(s.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			var transfers atomic.Int32
			if _, err := collectLike(t, restarted, spec, binding, sealed, data, &transfers); err != nil {
				t.Fatalf("resumed cut at %s is not collectable: %v", stage, err)
			}
			assertRetainedBytes(t, restarted, binding, 1, data)
			if rootEntries(t, restarted) != 1 {
				t.Fatal("cut recovery took another custody key")
			}
		})
	}
}

// Crash remnants that no fsync cut produces directly: an intent that was
// never renamed into place (torn, any content) and a complete bundle that was
// never renamed into place.
func TestUnpublishedCrashRemnantsAreResumed(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	for _, name := range []string{"torn-intent", "complete-pending-bundle", "empty-key"} {
		t.Run(name, func(t *testing.T) {
			s := fixtureStore(t, binary)
			key := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1))
			wantTransfers := int32(1)
			switch name {
			case "torn-intent", "empty-key":
				if err := os.Mkdir(key, 0700); err != nil {
					t.Fatal(err)
				}
				if name == "torn-intent" {
					if err := os.WriteFile(filepath.Join(key, "intent.json.pending"), []byte(`{"version":1,"refer`), 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "complete-pending-bundle":
				s.fault = func(at string) error {
					if at == "artifact.bundle:file_synced" {
						return syscall.EIO
					}
					return nil
				}
				if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
					t.Fatal("cut not reached")
				}
				s.fault = nil
				wantTransfers = 0
			}
			if _, err := s.Read(context.Background(), spec, binding, 1); err == nil {
				t.Fatal("remnant certified")
			}
			var transfers atomic.Int32
			if _, err := collectLike(t, s, spec, binding, sealed, data, &transfers); err != nil || transfers.Load() != wantTransfers {
				t.Fatalf("remnant not resumed: err=%v transfers=%d", err, transfers.Load())
			}
			assertRetainedBytes(t, s, binding, 1, data)
			if _, err := os.Stat(filepath.Join(key, "intent.json.pending")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("torn intent remained beside the published intent")
			}
		})
	}
}

// Verified custody stays immutable: a later Retain of the same result reads
// back the existing custody without consuming the source, whatever it holds.
func TestVerifiedCustodyIsNeverReplaced(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	s := fixtureStore(t, binary)
	receipt, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	before := snapshotFiles(t, s.root)
	var reads atomic.Int32
	got, err := s.Retain(context.Background(), spec, binding, sealed, countReader{bytes.NewReader(bytes.Repeat([]byte{'x'}, len(data))), &reads})
	if err != nil || got != receipt || reads.Load() != 0 {
		t.Fatalf("repeat Retain err=%v reads=%d", err, reads.Load())
	}
	after := snapshotFiles(t, s.root)
	if len(before) != len(after) {
		t.Fatal("verified custody changed")
	}
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("verified custody changed at %s", k)
		}
	}
	// A corrupted published bundle is never discarded or re-transferred.
	path := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1), "artifact.bundle")
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte{'#' ^ 0xff}, 0)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error { _, e := s.Read(context.Background(), spec, binding, 1); return e },
		func() error { _, e := s.Recover(context.Background(), spec, binding, 1); return e },
		func() error {
			_, e := s.Retain(context.Background(), spec, binding, sealed, countReader{bytes.NewReader(data), &reads})
			return e
		},
	} {
		if err := call(); err == nil || errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrResultInvalid) {
			t.Fatalf("corrupted published evidence classified as %v", err)
		}
	}
	if reads.Load() != 0 {
		t.Fatal("corrupted published evidence triggered a transfer")
	}
}

// P2 (audit finding 2, probe TestAudcusQuotaIsALifetimeCap): settled custody
// no longer holds a worst-case live reservation, so sequential results are
// not capped by QuotaBytes/reservation over the store's lifetime. Nothing is
// deleted to make room.
func TestSettledCustodyReleasesItsLiveReservation(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	limits, _ := limitsFor(nil)
	limits.QuotaBytes = 2 * reservation(limits)
	s := fixtureStore(t, binary, limits)
	for revision := int64(1); revision <= 4; revision++ {
		if _, err := s.Retain(context.Background(), spec, binding, revisionFixture(sealed, revision), bytes.NewReader(data)); err != nil {
			t.Fatalf("result %d refused: %v", revision, err)
		}
	}
	for revision := int64(1); revision <= 4; revision++ {
		if _, err := s.Read(context.Background(), spec, binding, revision); err != nil {
			t.Fatalf("settled result %d not retained: %v", revision, err)
		}
	}
}

// Live (unsettled) custody still holds a full reservation each; settling one
// frees exactly its live reservation and charges its actual bytes instead.
func TestLiveCustodyStillHoldsWorstCaseReservations(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	limits, _ := limitsFor(nil)
	limits.QuotaBytes = 2 * reservation(limits)
	limits.RetainedQuotaBytes = 1 << 20
	s := fixtureStore(t, binary, limits)
	for revision := int64(1); revision <= 2; revision++ {
		if _, err := s.Retain(context.Background(), spec, binding, revisionFixture(sealed, revision), &failingAfter{r: bytes.NewReader(data), n: 1, err: errors.New("reset")}); err == nil {
			t.Fatal("interrupted transfer accepted")
		}
	}
	var reads atomic.Int32
	if _, err := s.Retain(context.Background(), spec, binding, revisionFixture(sealed, 3), countReader{bytes.NewReader(data), &reads}); err == nil || reads.Load() != 0 {
		t.Fatal("third live result escaped the live quota")
	}
	var transfers atomic.Int32
	if _, err := collectLike(t, s, spec, binding, revisionFixture(sealed, 1), data, &transfers); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Retain(context.Background(), spec, binding, revisionFixture(sealed, 3), bytes.NewReader(data)); err != nil {
		t.Fatalf("settled custody did not free its live reservation: %v", err)
	}
	if rootEntries(t, s) != 3 {
		t.Fatal("unexpected key count")
	}
}

// The retained total bounds settled bytes; once it is used up new results
// are refused and every retained result stays readable (no automatic deletion).
func TestRetainedTotalRefusesNewResultsWithoutDeleting(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	limits, _ := limitsFor([]Limits{{RetainedQuotaBytes: 1}})
	limits.QuotaBytes = reservation(limits)
	s := fixtureStore(t, binary, limits)
	if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	if _, err := s.Retain(context.Background(), spec, binding, revisionFixture(sealed, 2), countReader{bytes.NewReader(data), &reads}); err == nil || reads.Load() != 0 {
		t.Fatal("retained total exceeded")
	}
	if _, err := s.Read(context.Background(), spec, binding, 1); err != nil || rootEntries(t, s) != 1 {
		t.Fatal("quota pressure changed retained evidence", err)
	}
	if _, err := limitsFor([]Limits{{RetainedQuotaBytes: -1}}); err == nil {
		t.Fatal("negative retained total accepted")
	}
	if _, err := limitsFor([]Limits{{QuotaBytes: 1 << 62, RetainedQuotaBytes: 1 << 62}}); err == nil {
		t.Fatal("overflowing total accepted")
	}
}

// P2 (audit finding 3, probe TestAudcusSlowImportDoesNotBurnQuotaPerRetry): a
// deterministic slow import keeps at most one preserved archive per key; later
// interrupted staging trees are discarded, not charged as new keys.
func TestSlowImportRetriesReuseOneArchiveSlot(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	wrapper := syntheticBinary(t, "for arg in \"$@\"; do if [ \"$arg\" = unbundle ]; then sleep 3; fi; done\nexec '"+binary+"' \"$@\"")
	limits, _ := limitsFor(nil)
	limits.Timeout = 1500 * time.Millisecond
	limits.QuotaBytes = 6 * reservation(limits)
	s := fixtureStore(t, wrapper, limits)
	if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
		t.Fatal("slow import succeeded")
	}
	var counts []int
	for i := 0; i < 4; i++ {
		_, _ = s.Recover(context.Background(), spec, binding, 1)
		counts = append(counts, rootEntries(t, s))
	}
	if counts[len(counts)-1] != 2 || counts[0] != 2 {
		t.Fatalf("slow import retries consumed reservations: %v", counts)
	}
	fast, err := New(s.root, binary, uint32(os.Geteuid()), limits)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fast.Recover(context.Background(), spec, binding, 1); err != nil {
		t.Fatalf("custody not completed once the import fits its deadline: %v", err)
	}
	if rootEntries(t, fast) != 2 {
		t.Fatal("completion took another key")
	}
}

// The discard of a second interrupted staging tree survives a crash at its
// directory sync and at any point of the tree removal.
func TestInterruptedImportDiscardCut(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	wrapper, _ := importCutGit(t, binary, "update-ref")
	s := fixtureStore(t, wrapper)
	if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
		t.Fatal("import cut not reached")
	}
	if _, err := s.Recover(context.Background(), spec, binding, 1); err == nil {
		t.Fatal("interrupted import certified")
	}
	if rootEntries(t, s) != 2 {
		t.Fatal("first interrupted import not preserved")
	}
	reached := false
	s.fault = func(at string) error {
		if at == "recover:discard_dir_synced" {
			reached = true
			return syscall.EIO
		}
		return nil
	}
	if _, err := s.Recover(context.Background(), spec, binding, 1); err == nil || !reached {
		t.Fatalf("discard cut not reached: %v", err)
	}
	restarted, err := New(s.root, binary, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Recover(context.Background(), spec, binding, 1); err != nil {
		t.Fatalf("discard cut not recoverable: %v", err)
	}
	if rootEntries(t, restarted) != 2 {
		t.Fatal("discard recovery took another key")
	}
	// A partly removed staging tree (crash during removal) is also rebuilt.
	s2 := fixtureStore(t, wrapper)
	if _, err := s2.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
		t.Fatal("import cut not reached")
	}
	_, _ = s2.Recover(context.Background(), spec, binding, 1)
	pending := filepath.Join(s2.root, keyFor(binding.SpecSHA256, 1), "repo.pending")
	if err := os.Remove(filepath.Join(pending, "HEAD")); err != nil {
		t.Fatal(err)
	}
	restarted, err = New(s2.root, binary, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := restarted.Recover(context.Background(), spec, binding, 1); err != nil || rootEntries(t, restarted) != 2 {
		t.Fatalf("partly removed staging not rebuilt: %v", err)
	}
}

// P3 (audit finding 4): bytes that match the sealed digest but fail
// verification end in a stable, typed terminal refusal. No re-transfer, no
// new key, and the same answer from every entry point and after a restart.
func TestDigestMatchingInvalidBundleIsTerminal(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	invalid := append(append([]byte(nil), data...), []byte("extra")...)
	_, bad := alteredBundle(t, invalid, a)
	spec, binding, sealed := identityFixture(t, bad)
	for _, path := range []string{"retain", "recover-pending"} {
		t.Run(path, func(t *testing.T) {
			s := fixtureStore(t, binary)
			if path == "recover-pending" {
				s.fault = func(at string) error {
					if at == "artifact.bundle:file_synced" {
						return syscall.EIO
					}
					return nil
				}
			}
			_, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(invalid))
			if path == "retain" && !errors.Is(err, ErrResultInvalid) {
				t.Fatalf("invalid result not classified: %v", err)
			}
			restarted, e := New(s.root, binary, uint32(os.Geteuid()))
			if e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 3; i++ {
				var transfers atomic.Int32
				if _, err := collectLike(t, restarted, spec, binding, sealed, invalid, &transfers); !errors.Is(err, ErrResultInvalid) || errors.Is(err, os.ErrNotExist) || transfers.Load() != 0 {
					t.Fatalf("pass %d: err=%v transfers=%d", i, err, transfers.Load())
				}
			}
			var reads atomic.Int32
			if _, err := restarted.Retain(context.Background(), spec, binding, sealed, countReader{bytes.NewReader(invalid), &reads}); !errors.Is(err, ErrResultInvalid) || reads.Load() != 0 {
				t.Fatalf("Retain err=%v reads=%d", err, reads.Load())
			}
			if rootEntries(t, restarted) != 1 {
				t.Fatal("invalid result took another key")
			}
			if _, err := os.Stat(filepath.Join(restarted.root, keyFor(binding.SpecSHA256, 1), "receipt.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid result was marked complete")
			}
			assertRetainedBytes(t, restarted, binding, 1, invalid)
		})
	}
}

// A deadline during classification is never a terminal verdict.
func TestDeadlineIsNotATerminalVerdict(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	s := fixtureStore(t, binary)
	s.fault = func(at string) error {
		if at == "artifact.bundle:dir_synced" {
			return syscall.EIO
		}
		return nil
	}
	if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); err == nil {
		t.Fatal("cut not reached")
	}
	s.fault = nil
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Recover(ctx, spec, binding, 1); err == nil || errors.Is(err, ErrResultInvalid) || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled recovery classified as %v", err)
	}
	if _, err := s.Recover(context.Background(), spec, binding, 1); err != nil {
		t.Fatal(err)
	}
}
