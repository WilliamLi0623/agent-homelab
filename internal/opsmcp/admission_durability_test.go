package opsmcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// intentDirectoryModel models the pre-rename power-loss boundary: file fsync
// preserves bytes, but only a successful directory fsync preserves a new name.
// All I/O is real; crash drops unsynced intent names from this private fixture.
// This is a permitted filesystem outcome, not a physical power-loss test or a
// model of rename recovery. Existing crash-cut tests cover publication separately.
type intentDirectoryModel struct {
	t       *testing.T
	dir     string
	durable map[string]bool
}

func (m *intentDirectoryModel) sync(path string) error {
	if filepath.Dir(path) != m.dir {
		m.t.Fatal("synced the wrong directory")
	}
	if err := syncJournalDir(path); err != nil {
		return err
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return err
	}
	m.durable = map[string]bool{}
	for _, entry := range entries {
		m.durable[entry.Name()] = true
	}
	return nil
}

func (m *intentDirectoryModel) crash() int {
	m.t.Helper()
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		m.t.Fatal(err)
	}
	dropped := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".ops-intent-") && !m.durable[entry.Name()] {
			if err := os.Remove(filepath.Join(m.dir, entry.Name())); err != nil {
				m.t.Fatal(err)
			}
			dropped++
		}
	}
	return dropped
}

func prepareAdmissionSave(t *testing.T, cfg Config, action string) (*Server, AdmissionTransition, func()) {
	t.Helper()
	if action == "capture" {
		admissionTransition(t, cfg.StatePath, AdmissionMaintenance, 1)
	}
	s := NewServer(nil, nil, cfg, NullAudit())
	unlock, err := s.lockJournal()
	if err != nil {
		t.Fatal(err)
	}
	unlock = sync.OnceFunc(unlock)
	t.Cleanup(unlock)
	req := transitionRequest(action, s.journal.Generation)
	next, err := nextAdmissionGate(s.journal.Gate, req)
	if err != nil {
		t.Fatal(err)
	}
	s.journal.Generation++
	s.journal.Gate = next
	s.journal.Transitions = append(s.journal.Transitions, admissionEvent{req, s.journal.Generation, next})
	return s, req, unlock
}

func TestAdmissionIntentDirectoryDurability(t *testing.T) {
	t.Parallel()
	for _, action := range []string{AdmissionMaintenance, AdmissionRecovery, "capture"} {
		for _, cut := range []string{"intent_synced", "witness_synced"} {
			for _, offset := range []uint64{0, 1} {
				t.Run(fmt.Sprintf("%s/%s/generation-offset-%d", action, cut, offset), func(t *testing.T) {
					cfg := testConfig(t)
					s, req, unlock := prepareAdmissionSave(t, cfg, action)
					beforeJournal := recoveryRead(t, cfg.StatePath)
					beforeLock := recoveryRead(t, cfg.StatePath+".lock")
					beforeInode, err := os.Stat(cfg.StatePath + ".lock")
					if err != nil {
						t.Fatal(err)
					}
					model := &intentDirectoryModel{t: t, dir: filepath.Dir(cfg.StatePath)}
					if err := model.sync(cfg.StatePath); err != nil {
						t.Fatal(err)
					}
					s.journalDirSync = model.sync
					crash := errors.New("synthetic power loss")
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
					dropped := model.crash()
					if dropped != 0 {
						t.Errorf("power loss dropped %d unsynced intent name(s)", dropped)
					}
					if !bytes.Equal(beforeJournal, recoveryRead(t, cfg.StatePath)) {
						t.Fatal("pre-publication crash changed original journal")
					}
					if cut == "intent_synced" && !bytes.Equal(beforeLock, recoveryRead(t, cfg.StatePath+".lock")) {
						t.Fatal("pre-witness crash changed original witness")
					}
					afterInode, err := os.Stat(cfg.StatePath + ".lock")
					if err != nil || !os.SameFile(beforeInode, afterInode) {
						t.Fatal("crash replaced lock inode", err)
					}
					cfg.ClientGeneration = req.ExpectedGeneration + offset
					p := newFakeProxmox()
					preserveAdmissionEvidence(t, cfg, func() error {
						restarted := NewServer(p, nil, cfg, NullAudit())
						startup := restarted.CheckAdmission()
						_, mutation := restarted.CreateWorker(context.Background(), CreateWorkerRequest{
							ProfileStandard, "replacement", "replacement:attempt:1:create"})
						if admissionReason(startup) != "incomplete_transition" ||
							admissionReason(mutation) != "incomplete_transition" || p.createCalls != 0 {
							t.Errorf("startup=%v mutation=%v backend_effects=%d", startup, mutation, p.createCalls)
						}
						return mutation
					})
					preserveAdmissionEvidence(t, cfg, func() error {
						_, err := TransitionAdmission(cfg.StatePath, req)
						if admissionReason(err) != "incomplete_transition" {
							t.Errorf("incomplete transition was not refused: %v", err)
						}
						return err
					})
				})
			}
		}
	}
}

func TestAdmissionDirectorySyncErrorsFailClosed(t *testing.T) {
	t.Parallel()
	for _, failAt := range []int{1, 2} {
		t.Run(fmt.Sprintf("sync-%d", failAt), func(t *testing.T) {
			cfg := testConfig(t)
			s, _, unlock := prepareAdmissionSave(t, cfg, AdmissionMaintenance)
			beforeJournal := recoveryRead(t, cfg.StatePath)
			beforeLock := recoveryRead(t, cfg.StatePath+".lock")
			beforeInode, err := os.Stat(cfg.StatePath + ".lock")
			if err != nil {
				t.Fatal(err)
			}
			failure := errors.New("synthetic directory sync failure")
			calls := 0
			s.journalDirSync = func(path string) error {
				calls++
				if calls == failAt {
					return failure
				}
				return syncJournalDir(path)
			}
			if err := s.save(); !errors.Is(err, failure) || !s.writeFailed || calls != failAt {
				t.Fatalf("sync error not retained: err=%v writeFailed=%v calls=%d", err, s.writeFailed, calls)
			}
			if failAt == 1 && (!bytes.Equal(beforeJournal, recoveryRead(t, cfg.StatePath)) ||
				!bytes.Equal(beforeLock, recoveryRead(t, cfg.StatePath+".lock"))) {
				t.Fatal("failed intent directory sync published journal or witness")
			}
			preserveAdmissionEvidence(t, cfg, func() error {
				if err := s.save(); !errors.Is(err, ErrOutcomeUncertain) || calls != failAt {
					t.Fatal("failed write was retried", err)
				}
				return nil
			})
			unlock()
			afterInode, err := os.Stat(cfg.StatePath + ".lock")
			if err != nil || !os.SameFile(beforeInode, afterInode) {
				t.Fatal("sync error replaced lock inode", err)
			}
			for _, generation := range []uint64{1, 2} {
				cfg.ClientGeneration = generation
				preserveAdmissionEvidence(t, cfg, func() error {
					p := newFakeProxmox()
					restarted := NewServer(p, nil, cfg, NullAudit())
					if err := restarted.CheckAdmission(); admissionReason(err) == "" {
						t.Fatal("sync failure admitted startup", err)
					}
					_, err := restarted.CreateWorker(context.Background(), CreateWorkerRequest{
						ProfileStandard, "replacement", "replacement:attempt:1:create"})
					if admissionReason(err) == "" || p.createCalls != 0 {
						t.Fatal("sync failure admitted mutation", err, p.createCalls)
					}
					return err
				})
			}
		})
	}
}
