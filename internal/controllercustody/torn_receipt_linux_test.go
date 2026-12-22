//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

type tornReceiptFixture struct {
	store   *Store
	spec    workerprotocol.Spec
	binding workerprotocol.Binding
	sealed  workerprotocol.SealedResult
	data    []byte
	receipt Receipt
	key     string
	intent  []byte
}

// newTornReceiptFixture settles a result and then takes its receipt away: the
// state left by a failed receipt publication, before its pending file is added.
func newTornReceiptFixture(t *testing.T) tornReceiptFixture {
	t.Helper()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	store := fixtureStore(t, binary)
	receipt, err := store.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(store.root, keyFor(binding.SpecSHA256, 1))
	intent, err := os.ReadFile(filepath.Join(key, "intent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(key, "receipt.json")); err != nil {
		t.Fatal(err)
	}
	return tornReceiptFixture{store, spec, binding, sealed, data, receipt, key, intent}
}

func (f tornReceiptFixture) writePending(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.key, "receipt.json.pending"), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f tornReceiptFixture) assertSettled(t *testing.T) {
	t.Helper()
	stored, err := os.ReadFile(filepath.Join(f.key, "receipt.json"))
	if err != nil || !bytes.Equal(stored, f.intent) {
		t.Fatalf("receipt.json does not equal the intent: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(f.key, "receipt.json.pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("receipt.json.pending left behind: %v", err)
	}
	if got, err := f.store.Read(context.Background(), f.spec, f.binding, 1); err != nil || got != f.receipt {
		t.Fatalf("settled custody not readable: %v", err)
	}
}

// A receipt.json.pending torn by ENOSPC or
// a power loss was never published and is derived from the intent. It must not
// wedge the key.
func TestRecoverDiscardsTornReceiptPending(t *testing.T) {
	t.Parallel()
	torn := map[string]func([]byte) []byte{
		"empty":       func([]byte) []byte { return nil },
		"truncated":   func(b []byte) []byte { return b[:len(b)/2] },
		"zero-filled": func(b []byte) []byte { return make([]byte, len(b)) },
	}
	for name, tear := range torn {
		t.Run(name+"/recover", func(t *testing.T) {
			f := newTornReceiptFixture(t)
			f.writePending(t, tear(f.intent))
			if _, err := f.store.Read(context.Background(), f.spec, f.binding, 1); !errors.Is(err, ErrCustody) {
				t.Fatalf("Read certified an unpublished receipt: %v", err)
			}
			if left, err := os.ReadFile(filepath.Join(f.key, "receipt.json.pending")); err != nil || !bytes.Equal(left, tear(f.intent)) {
				t.Fatalf("Read changed the pending receipt: %v", err)
			}
			got, err := f.store.Recover(context.Background(), f.spec, f.binding, 1)
			if err != nil || got != f.receipt {
				t.Fatalf("torn pending receipt wedges Recover: %v", err)
			}
			f.assertSettled(t)
		})
		t.Run(name+"/retain", func(t *testing.T) {
			f := newTornReceiptFixture(t)
			f.writePending(t, tear(f.intent))
			got, err := f.store.Retain(context.Background(), f.spec, f.binding, f.sealed, bytes.NewReader(f.data))
			if err != nil || got != f.receipt {
				t.Fatalf("torn pending receipt wedges Retain: %v", err)
			}
			f.assertSettled(t)
		})
	}
}

// Every persistence cut of the discard and the republication stays recoverable.
func TestTornReceiptPendingDiscardCuts(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"receipt.json:discard_dir_synced", "receipt.json:file_synced", "receipt.json:dir_synced"} {
		t.Run(stage, func(t *testing.T) {
			f := newTornReceiptFixture(t)
			f.writePending(t, f.intent[:1])
			reached := false
			f.store.fault = func(at string) error {
				if at == stage {
					reached = true
					return syscall.ENOSPC
				}
				return nil
			}
			if _, err := f.store.Recover(context.Background(), f.spec, f.binding, 1); !errors.Is(err, ErrCustody) || !reached {
				t.Fatalf("cut not reached or not reported: reached=%t err=%v", reached, err)
			}
			f.store.fault = nil
			if got, err := f.store.Recover(context.Background(), f.spec, f.binding, 1); err != nil || got != f.receipt {
				t.Fatalf("cut not recoverable: %v", err)
			}
			f.assertSettled(t)
		})
	}
}

// Anything but a readable, privately owned regular file with differing bytes,
// next to verified objects and no published receipt, still fails closed and is
// left in place.
func TestReceiptPendingDiscardStaysFailClosed(t *testing.T) {
	t.Parallel()
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cases := map[string]func(t *testing.T, f tornReceiptFixture, pending string){
		"wider-mode": func(t *testing.T, f tornReceiptFixture, pending string) {
			f.writePending(t, nil)
			must(t, os.Chmod(pending, 0640))
		},
		"hardlink": func(t *testing.T, f tornReceiptFixture, pending string) {
			f.writePending(t, nil)
			must(t, os.Link(pending, filepath.Join(t.TempDir(), "other-name")))
		},
		"symlink": func(t *testing.T, f tornReceiptFixture, pending string) {
			must(t, os.Symlink("intent.json", pending))
		},
		"directory": func(t *testing.T, f tornReceiptFixture, pending string) {
			must(t, os.Mkdir(pending, 0700))
		},
		"oversized": func(t *testing.T, f tornReceiptFixture, pending string) {
			f.writePending(t, make([]byte, workerprotocol.MaxMetadata+1))
		},
		"corrupt-repository": func(t *testing.T, f tornReceiptFixture, pending string) {
			f.writePending(t, nil)
			must(t, os.WriteFile(filepath.Join(f.key, "repo.git", "config"), []byte("[include]\npath=/outside\n"), 0600))
		},
		"corrupt-bundle": func(t *testing.T, f tornReceiptFixture, pending string) {
			f.writePending(t, nil)
			must(t, os.WriteFile(filepath.Join(f.key, "artifact.bundle"), f.data[:len(f.data)-1], 0600))
		},
		"differing-receipt-exists": func(t *testing.T, f tornReceiptFixture, pending string) {
			f.writePending(t, nil)
			must(t, os.WriteFile(filepath.Join(f.key, "receipt.json"), f.intent[:1], 0600))
		},
	}
	for name, arrange := range cases {
		t.Run(name, func(t *testing.T) {
			f := newTornReceiptFixture(t)
			pending := filepath.Join(f.key, "receipt.json.pending")
			arrange(t, f, pending)
			if _, err := f.store.Recover(context.Background(), f.spec, f.binding, 1); !errors.Is(err, ErrCustody) {
				t.Fatalf("Recover did not fail closed: %v", err)
			}
			if _, err := os.Lstat(pending); err != nil {
				t.Fatalf("pending entry was discarded: %v", err)
			}
		})
	}
	t.Run("settled-receipt-exists", func(t *testing.T) {
		f := newTornReceiptFixture(t)
		f.writePending(t, f.intent[:1])
		must(t, os.WriteFile(filepath.Join(f.key, "receipt.json"), f.intent, 0600))
		if got, err := f.store.Recover(context.Background(), f.spec, f.binding, 1); err != nil || got != f.receipt {
			t.Fatalf("settled custody not readable: %v", err)
		}
		if left, err := os.ReadFile(filepath.Join(f.key, "receipt.json.pending")); err != nil || !bytes.Equal(left, f.intent[:1]) {
			t.Fatalf("pending file touched although receipt.json exists: %v", err)
		}
	})
}
