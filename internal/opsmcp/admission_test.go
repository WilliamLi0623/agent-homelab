package opsmcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAdmissionMissingJournalDoesNotBootstrap(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	if err := os.Remove(cfg.StatePath); err != nil {
		t.Fatal(err)
	}
	// Existing lock evidence must survive a missing journal, including its inode.
	if err := os.WriteFile(cfg.StatePath+".lock", []byte("synthetic retained evidence\n"), 0600); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(cfg.StatePath + ".lock")
	p := newFakeProxmox()
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	_, err := s.CreateWorker(context.Background(), CreateWorkerRequest{
		Profile: ProfileStandard, CardID: "c1", IdempotencyKey: "c1:attempt:1:create",
	})
	if err == nil || p.createCalls != 0 {
		t.Fatalf("missing journal admitted a backend effect: error=%v calls=%d", err, p.createCalls)
	}
	if _, err := os.Stat(cfg.StatePath); !os.IsNotExist(err) {
		t.Fatal("missing journal was recreated")
	}
	after, _ := os.Stat(cfg.StatePath + ".lock")
	if !os.SameFile(before, after) || string(recoveryRead(t, cfg.StatePath+".lock")) != "synthetic retained evidence\n" {
		t.Fatal("lock evidence changed")
	}
}

func TestAdmissionMaintenanceBlocksBackendReads(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	admissionTransition(t, cfg.StatePath, AdmissionMaintenance, 1)
	p := newFakeProxmox()
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	if _, err := s.ListWorkers(context.Background()); admissionReason(err) != AdmissionMaintenance {
		t.Fatalf("maintenance admitted a backend read: %v", err)
	}
}

func TestAdmissionMaintenanceCoversEveryReadEntry(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	admissionTransition(t, cfg.StatePath, AdmissionMaintenance, 1)
	// Nil adapters make any admission bypass observable without network access.
	s := NewServer(nil, nil, cfg, NullAudit())
	for name, call := range map[string]func() error{
		"list":             func() error { _, err := s.ListWorkers(context.Background()); return err },
		"worker":           func() error { _, err := s.GetWorker(context.Background(), 3000); return err },
		"reconcile-worker": func() error { _, err := s.ReconcileWorker(context.Background(), 3000, "c1"); return err },
		"run":              func() error { _, err := s.GetRun(context.Background(), "run1"); return err },
		"events":           func() error { _, err := s.TailRun(context.Background(), "run1", 10); return err },
		"reconcile-run":    func() error { _, err := s.ReconcileRun(context.Background(), "run1"); return err },
		"audit-open":       func() error { _, err := s.OpenAuditSink(); return err },
	} {
		t.Run(name, func(t *testing.T) {
			err := preserveAdmissionEvidence(t, cfg, call)
			if admissionReason(err) != AdmissionMaintenance {
				t.Fatal("read bypassed maintenance", err)
			}
		})
	}
}

func admissionReason(err error) string {
	var e *AdmissionError
	if !errors.As(err, &e) || !errors.Is(err, ErrOutcomeUncertain) || ExitCodeFor(err) != 78 {
		return ""
	}
	return e.Reason
}

func transitionRequest(action string, generation uint64) AdmissionTransition {
	r := AdmissionTransition{ID: action, Action: action, ExpectedGeneration: generation,
		Authorization: "synthetic-owner-receipt", JournalVersion: journalVersion}
	if action == "capture" || action == "resume" {
		r.SnapshotID = "synthetic-snapshot"
	}
	if action == "resume" {
		r.ManifestSHA256 = strings.Repeat("a", 64)
	}
	return r
}

func admissionTransition(t *testing.T, path, action string, generation uint64) AdmissionState {
	t.Helper()
	got, err := TransitionAdmission(path, transitionRequest(action, generation))
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func preserveAdmissionEvidence(t *testing.T, cfg Config, call func() error) error {
	t.Helper()
	paths, err := filepath.Glob(cfg.StatePath + "*")
	if err != nil {
		t.Fatal(err)
	}
	intents, err := filepath.Glob(filepath.Join(filepath.Dir(cfg.StatePath), ".ops-intent-*"))
	if err != nil {
		t.Fatal(err)
	}
	paths = append(paths, intents...)
	type evidence struct {
		bytes []byte
		info  os.FileInfo
	}
	saved := map[string]evidence{}
	for _, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		saved[path] = evidence{recoveryRead(t, path), info}
	}
	err = call()
	after, _ := filepath.Glob(cfg.StatePath + "*")
	intents, _ = filepath.Glob(filepath.Join(filepath.Dir(cfg.StatePath), ".ops-intent-*"))
	after = append(after, intents...)
	if len(paths) != len(after) {
		t.Fatal("refusal created evidence")
	}
	for path, want := range saved {
		got, e := os.Lstat(path)
		if e != nil || !os.SameFile(want.info, got) ||
			!bytes.Equal(want.bytes, recoveryRead(t, path)) {
			t.Fatal("refusal modified original evidence")
		}
	}
	return err
}

func TestAdmissionRefusalsPreserveEvidence(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"missing", "missing-lock", "missing-both", "older", "newer", "same-generation-changed",
		"future-format", "legacy-format", "corrupt", "stale-client", "zero-client", "future-client", "copied-lock", "torn-witness", "retained-intent"} {
		t.Run(variant, func(t *testing.T) {
			cfg := testConfig(t)
			old := recoveryRead(t, cfg.StatePath)
			admissionTransition(t, cfg.StatePath, AdmissionMaintenance, 1)
			admissionTransition(t, cfg.StatePath, "capture", 2)
			admissionTransition(t, cfg.StatePath, "resume", 3)
			cfg.ClientGeneration = 4
			current := recoveryRead(t, cfg.StatePath)
			recoveryWrite(t, cfg.StatePath+".run-synthetic", []byte("synthetic pinned evidence"))
			switch variant {
			case "retained-intent":
				recoveryWrite(t, filepath.Join(filepath.Dir(cfg.StatePath), ".ops-intent-synthetic"), []byte("synthetic retained intent"))
			case "missing":
				os.Remove(cfg.StatePath)
			case "missing-lock":
				os.Remove(cfg.StatePath + ".lock")
			case "missing-both":
				os.Remove(cfg.StatePath)
				os.Remove(cfg.StatePath + ".lock")
			case "older":
				recoveryWrite(t, cfg.StatePath, old)
			case "newer":
				// Real future journal bytes with their valid transition log,
				// paired with the earlier stable-inode witness.
				lock := recoveryRead(t, cfg.StatePath+".lock")
				req := transitionRequest(AdmissionRecovery, 4)
				if _, err := TransitionAdmission(cfg.StatePath, req); err != nil {
					t.Fatal(err)
				}
				recoveryWrite(t, cfg.StatePath+".lock", lock)
				cfg.ClientGeneration = 5
			case "same-generation-changed":
				recoveryWrite(t, cfg.StatePath, append(current, '\n'))
			case "future-format":
				recoveryWrite(t, cfg.StatePath, bytes.Replace(current, []byte(`"Version":3`), []byte(`"Version":4`), 1))
			case "legacy-format":
				recoveryWrite(t, cfg.StatePath, []byte(`{"Version":2,"Operations":{}}`))
			case "corrupt":
				recoveryWrite(t, cfg.StatePath, []byte("{"))
			case "stale-client":
				cfg.ClientGeneration = 1
			case "zero-client":
				cfg.ClientGeneration = 0
			case "future-client":
				cfg.ClientGeneration = 5
			case "copied-lock":
				// Same bytes at a new inode cannot establish continuity.
				lock := recoveryRead(t, cfg.StatePath+".lock")
				if err := os.Rename(cfg.StatePath+".lock", cfg.StatePath+".lock.retained"); err != nil {
					t.Fatal(err)
				}
				recoveryWrite(t, cfg.StatePath+".lock", lock)
			case "torn-witness":
				f, err := os.OpenFile(cfg.StatePath+".lock", os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				f.WriteString("{")
				f.Close()
			}
			p := newFakeProxmox()
			err := preserveAdmissionEvidence(t, cfg, func() error {
				s := NewServer(p, newFakeSSH(), cfg, NullAudit())
				if err := s.CheckAdmission(); admissionReason(err) == "" {
					t.Fatalf("startup admitted %s: %v", variant, err)
				}
				_, err := s.CreateWorker(context.Background(), CreateWorkerRequest{
					Profile: ProfileStandard, CardID: "replacement", IdempotencyKey: "replacement:attempt:1:create"})
				return err
			})
			if admissionReason(err) == "" || p.createCalls != 0 {
				t.Fatalf("refusal = %v effects = %d", err, p.createCalls)
			}
		})
	}
}

func TestAdmissionTransitionsAreDurableIdempotentAndMonotonic(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	stale := NewServer(nil, nil, cfg, NullAudit())
	for i, action := range []string{AdmissionMaintenance, "capture", "resume"} {
		r := transitionRequest(action, uint64(i+1))
		state, err := TransitionAdmission(cfg.StatePath, r)
		if err != nil || state.Generation != uint64(i+2) {
			t.Fatalf("%s: %+v %v", action, state, err)
		}
		err = preserveAdmissionEvidence(t, cfg, func() error {
			again, err := TransitionAdmission(cfg.StatePath, r)
			if again != state {
				t.Fatal("idempotent transition changed result")
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		// New process objects reload state; neither maintenance nor capture
		// admits an issuer, even if it presents the current generation.
		fresh := cfg
		fresh.ClientGeneration = state.Generation
		got := NewServer(nil, nil, fresh, NullAudit()).CheckAdmission()
		if action == "resume" {
			if got != nil {
				t.Fatal(got)
			}
		} else if admissionReason(got) == "" {
			t.Fatal("restart opened gate", got)
		}
	}
	if admissionReason(stale.CheckAdmission()) != "client_generation" {
		t.Fatal("old client survived resume")
	}
	before := recoveryRead(t, cfg.StatePath)
	// A lost old acknowledgment cannot close or reopen the current gate again.
	admissionTransition(t, cfg.StatePath, AdmissionMaintenance, 1)
	if !bytes.Equal(before, recoveryRead(t, cfg.StatePath)) {
		t.Fatal("old transition replayed")
	}
	r := transitionRequest(AdmissionMaintenance, 1)
	r.Authorization = "changed"
	if _, err := TransitionAdmission(cfg.StatePath, r); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatal(err)
	}
}

func TestAdmissionInvalidResumeNeverOpensGate(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"no-capture", "wrong-snapshot", "no-receipt", "wrong-version", "no-digest", "stale"} {
		t.Run(change, func(t *testing.T) {
			cfg := testConfig(t)
			admissionTransition(t, cfg.StatePath, AdmissionRecovery, 1)
			if change != "no-capture" {
				admissionTransition(t, cfg.StatePath, "capture", 2)
			}
			r := transitionRequest("resume", 3)
			switch change {
			case "wrong-snapshot":
				r.SnapshotID = "other"
			case "no-receipt":
				r.Authorization = ""
			case "wrong-version":
				r.JournalVersion++
			case "no-digest":
				r.ManifestSHA256 = ""
			case "stale":
				r.ExpectedGeneration = 1
			}
			err := preserveAdmissionEvidence(t, cfg, func() error {
				_, err := TransitionAdmission(cfg.StatePath, r)
				return err
			})
			if admissionReason(err) == "" {
				t.Fatal("unsafe resume admitted", err)
			}
		})
	}
}

func TestAdmissionCrashCutsRetainClosedGateAndIntent(t *testing.T) {
	t.Parallel()
	for _, action := range []string{AdmissionMaintenance, AdmissionRecovery, "capture"} {
		for _, cut := range []string{"intent_synced", "witness_synced", "journal_renamed"} {
			t.Run(action+"/"+cut, func(t *testing.T) {
				cfg := testConfig(t)
				if action == "capture" {
					admissionTransition(t, cfg.StatePath, AdmissionMaintenance, 1)
				}
				s := NewServer(nil, nil, cfg, NullAudit())
				unlock, err := s.lockJournal()
				if err != nil {
					t.Fatal(err)
				}
				beforeJournal := recoveryRead(t, cfg.StatePath)
				beforeLock := recoveryRead(t, cfg.StatePath+".lock")
				beforeInode, err := os.Stat(cfg.StatePath + ".lock")
				if err != nil {
					t.Fatal(err)
				}
				r := transitionRequest(action, s.journal.Generation)
				next, err := nextAdmissionGate(s.journal.Gate, r)
				if err != nil {
					t.Fatal(err)
				}
				s.journal.Generation++
				s.journal.Gate = next
				s.journal.Transitions = append(s.journal.Transitions, admissionEvent{r, s.journal.Generation, next})
				intent, err := json.Marshal(s.journal)
				if err != nil {
					t.Fatal(err)
				}
				crash := errors.New("synthetic crash")
				s.journalFault = func(point string) error {
					if point == cut {
						return crash
					}
					return nil
				}
				if err := s.save(); !errors.Is(err, crash) {
					t.Fatal("crash cut not reached", err)
				}
				unlock()
				files, err := filepath.Glob(filepath.Join(filepath.Dir(cfg.StatePath), ".ops-intent-*"))
				if err != nil {
					t.Fatal(err)
				}
				if cut != "journal_renamed" {
					if len(files) != 1 || !bytes.Equal(intent, recoveryRead(t, files[0])) {
						t.Fatal("intent evidence lost")
					}
					if !bytes.Equal(beforeJournal, recoveryRead(t, cfg.StatePath)) {
						t.Fatal("unpublished journal changed")
					}
				} else if len(files) != 0 || !bytes.Equal(intent, recoveryRead(t, cfg.StatePath)) {
					t.Fatal("renamed journal does not retain intent")
				}
				if cut == "intent_synced" && !bytes.Equal(beforeLock, recoveryRead(t, cfg.StatePath+".lock")) {
					t.Fatal("pre-witness cut changed witness")
				}
				afterInode, err := os.Stat(cfg.StatePath + ".lock")
				if err != nil || !os.SameFile(beforeInode, afterInode) {
					t.Fatal("crash changed lock inode", err)
				}
				for _, generation := range []uint64{r.ExpectedGeneration, r.ExpectedGeneration + 1} {
					t.Run(fmt.Sprintf("generation-%d", generation), func(t *testing.T) {
						cfg.ClientGeneration = generation
						p := newFakeProxmox()
						err := preserveAdmissionEvidence(t, cfg, func() error {
							s := NewServer(p, nil, cfg, NullAudit())
							if err := s.CheckAdmission(); admissionReason(err) == "" {
								t.Errorf("crash reopened startup admission: %v", err)
							}
							_, err := s.CreateWorker(context.Background(), CreateWorkerRequest{
								ProfileStandard, "replacement", "replacement:attempt:1:create"})
							if admissionReason(err) == "" || p.createCalls != 0 {
								t.Errorf("crash admitted a mutation: error=%v effects=%d", err, p.createCalls)
							}
							return err
						})
						if admissionReason(err) == "" {
							t.Fatal("crash reopened admission", err)
						}
					})
				}
				if cut != "journal_renamed" {
					err := preserveAdmissionEvidence(t, cfg, func() error {
						_, err := TransitionAdmission(cfg.StatePath, r)
						return err
					})
					if admissionReason(err) == "" {
						t.Fatal("incomplete transition was replayed", err)
					}
				}
			})
		}
	}
}

func TestAdmissionWitnessCapacityPreservesReadablePair(t *testing.T) {
	t.Parallel()
	for _, excess := range []int{0, 1} {
		t.Run(fmt.Sprintf("prospective-excess-%d", excess), func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			// Build valid consecutive records on the original inode. Leading
			// whitespace keeps each record under bufio.Scanner's 64 KiB token
			// limit while reaching the exact 16 MiB reader boundary (or one
			// byte over it), independent of inode digits.
			initial := recoveryRead(t, cfg.StatePath+".lock")
			var w journalWitness
			if err := json.Unmarshal(bytes.TrimSpace(initial), &w); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			buf.Write(initial)
			pad := bytes.Repeat([]byte(" "), 32<<10)
			var nextLine []byte
			for {
				w.Sequence++
				line, err := json.Marshal(w)
				if err != nil {
					t.Fatal(err)
				}
				nextLine = append(line, '\n')
				paddedLine := append(append([]byte(nil), pad...), nextLine...)
				if buf.Len()+len(paddedLine)+len(nextLine) > 16<<20 {
					break
				}
				buf.Write(paddedLine)
			}
			padding := (16 << 20) - buf.Len() - len(nextLine) + excess
			data := append(bytes.Repeat([]byte(" "), padding), buf.Bytes()...)
			f, err := os.OpenFile(cfg.StatePath+".lock", os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteAt(data, 0); err != nil {
				t.Fatal(err)
			}
			if err := f.Sync(); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			save := func() error {
				s := NewServer(nil, nil, cfg, NullAudit())
				unlock, err := s.lockJournal()
				if err != nil {
					t.Fatal("readable pair rejected", err)
				}
				defer unlock()
				return s.save()
			}
			if excess == 0 {
				if err := save(); err != nil {
					t.Fatal("exact-boundary write refused", err)
				}
				if info, err := os.Stat(cfg.StatePath + ".lock"); err != nil || info.Size() != 16<<20 {
					t.Fatal("write missed exact reader boundary", err)
				}
			}
			if err := NewServer(nil, nil, cfg, NullAudit()).CheckAdmission(); err != nil {
				t.Fatal("last readable pair refused", err)
			}
			err = preserveAdmissionEvidence(t, cfg, func() error {
				err := save()
				if admissionReason(err) != "witness_capacity" {
					t.Errorf("overflowing write was not refused: %v", err)
				}
				return err
			})
			if admissionReason(err) != "witness_capacity" {
				t.Fatal(err)
			}
			// Restart, a real operation's intent, and a transition all retain
			// the readable pair; no intent remnant or backend mutation is made.
			p := newFakeProxmox()
			preserveAdmissionEvidence(t, cfg, func() error {
				s := NewServer(p, nil, cfg, NullAudit())
				if err := s.CheckAdmission(); err != nil {
					t.Fatal("capacity refusal damaged startup", err)
				}
				_, err := s.CreateWorker(context.Background(), CreateWorkerRequest{
					ProfileStandard, "replacement", "replacement:attempt:1:create"})
				if !errors.Is(err, ErrOutcomeUncertain) || p.createCalls != 0 {
					t.Fatal("capacity refusal admitted a mutation", err, p.createCalls)
				}
				_, err = TransitionAdmission(cfg.StatePath, transitionRequest(AdmissionMaintenance, 1))
				if admissionReason(err) != "witness_capacity" {
					t.Fatal("capacity refusal admitted a transition", err)
				}
				return err
			})
		})
	}
}

func TestAdmissionFreshKeyAndCardCannotEscapeUnknown(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	p := &recoveryPlatform{fakeProxmox: newFakeProxmox(), lost: "create"}
	s := NewServer(p, newFakeSSH(), cfg, NullAudit())
	if _, err := s.CreateWorker(context.Background(), CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"}); !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatal(err)
	}
	for _, req := range []CreateWorkerRequest{{ProfileStandard, "c1", "c1:attempt:2:create"}, {ProfileStandard, "replacement", "replacement:attempt:1:create"}} {
		err := preserveAdmissionEvidence(t, cfg, func() error {
			_, err := NewServer(p, newFakeSSH(), cfg, NullAudit()).CreateWorker(context.Background(), req)
			return err
		})
		if !errors.Is(err, ErrOutcomeUncertain) || p.createCalls != 1 {
			t.Fatal("UNKNOWN escaped", err)
		}
	}
	admissionTransition(t, cfg.StatePath, AdmissionRecovery, 1)
	admissionTransition(t, cfg.StatePath, "capture", 2)
	if _, err := TransitionAdmission(cfg.StatePath, transitionRequest("resume", 3)); admissionReason(err) != "unknown_operation" {
		t.Fatal(err)
	}
}

func TestAdmissionTwoClientsSerializeOneMutation(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	p := newFakeProxmox()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := NewServer(p, newFakeSSH(), cfg, NullAudit()).CreateWorker(context.Background(),
				CreateWorkerRequest{ProfileStandard, "c1", "c1:attempt:1:create"})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if p.createCalls != 1 {
		t.Fatal("concurrent mutation replayed")
	}
}

func TestAdmissionInitializationNeverRepairsEvidence(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	err := preserveAdmissionEvidence(t, cfg, func() error { return InitializeJournal(cfg.StatePath) })
	if admissionReason(err) == "" {
		t.Fatal("reinitialized journal")
	}
	os.Remove(cfg.StatePath)
	err = preserveAdmissionEvidence(t, cfg, func() error { return InitializeJournal(cfg.StatePath) })
	if admissionReason(err) == "" {
		t.Fatal("repaired missing journal")
	}
}

func TestAdmissionRejectsAmbiguousFormat(t *testing.T) {
	t.Parallel()
	for _, mutate := range []func([]byte) []byte{
		func(b []byte) []byte { return bytes.Replace(b, []byte(`"Generation":1`), []byte(`"generation":1`), 1) },
		func(b []byte) []byte {
			return bytes.Replace(b, []byte(`"Gate":"active"`), []byte(`"Gate":"maintenance","Gate":"active"`), 1)
		},
		func(b []byte) []byte { return append(b, []byte(`{}`)...) },
	} {
		cfg := testConfig(t)
		recoveryWrite(t, cfg.StatePath, mutate(recoveryRead(t, cfg.StatePath)))
		if admissionReason(NewServer(nil, nil, cfg, NullAudit()).CheckAdmission()) == "" {
			t.Fatal("ambiguous journal accepted")
		}
	}
}
