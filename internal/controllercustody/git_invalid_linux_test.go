//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

func TestGitInvalidBundleReleasesLiveReservation(t *testing.T) {
	t.Parallel()
	binary, path, a, data := bundleFixture(t)
	repo := filepath.Dir(path)
	cases := map[string]func(t *testing.T) ([]byte, workerprotocol.Artifact){
		"unrelated-base": func(t *testing.T) ([]byte, workerprotocol.Artifact) {
			tree := fixtureGit(t, repo, nil, "mktree")
			other := fixtureGit(t, repo, nil, "commit-tree", tree, "-m", "unrelated fixture")
			pack := fixturePack(t, repo, []byte(a.Base+"\n"+other+"\n"), "--stdout", "--revs")
			bad := a
			bad.Result = other
			raw := append([]byte("# v2 git bundle\n"+other+" "+bad.Ref+"\n\n"), pack...)
			_, bad = alteredBundle(t, raw, bad)
			return raw, bad
		},
		"missing-base": func(t *testing.T) ([]byte, workerprotocol.Artifact) {
			bad := a
			bad.Base = strings.Repeat("1", 40)
			return data, bad
		},
		"missing-object": func(t *testing.T) ([]byte, workerprotocol.Artifact) {
			pack := fixturePack(t, repo, []byte(a.Result+"\n"), "--stdout")
			bad := a
			bad.Base = a.Result
			raw := append([]byte("# v2 git bundle\n"+a.Result+" "+bad.Ref+"\n\n"), pack...)
			_, bad = alteredBundle(t, raw, bad)
			return raw, bad
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			raw, bad := build(t)
			spec, binding, sealed := identityFixture(t, bad)
			limits, _ := limitsFor([]Limits{{RetainedQuotaBytes: 1 << 20}})
			limits.QuotaBytes = reservation(limits)
			s := fixtureStore(t, binary, limits)
			if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(raw)); !errors.Is(err, ErrResultInvalid) {
				t.Fatalf("expected ErrResultInvalid, got %v", err)
			}
			key := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1))
			if _, err := os.Stat(filepath.Join(key, "invalid.json")); err != nil {
				t.Fatalf("terminal verdict not recorded: %v", err)
			}
			for _, absent := range []string{"receipt.json", "repo.pending", "repo.git"} {
				if _, err := os.Stat(filepath.Join(key, absent)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected %s to be absent, got err=%v", absent, err)
				}
			}
			assertRetainedBytes(t, s, binding, 1, raw)
			for _, call := range []struct {
				label string
				fn    func() error
			}{
				{"Read", func() error { _, e := s.Read(context.Background(), spec, binding, 1); return e }},
				{"Recover", func() error { _, e := s.Recover(context.Background(), spec, binding, 1); return e }},
				{"Retain", func() error {
					var reads atomic.Int32
					_, e := s.Retain(context.Background(), spec, binding, sealed, countReader{bytes.NewReader(raw), &reads})
					if reads.Load() != 0 {
						t.Fatalf("Retain re-read source %d times", reads.Load())
					}
					return e
				}},
			} {
				if e := call.fn(); !errors.Is(e, ErrResultInvalid) {
					t.Fatalf("%s returned %v, want ErrResultInvalid", call.label, e)
				}
			}
			if got := rootEntries(t, s); got != 1 {
				t.Fatalf("rootEntries=%d, want 1", got)
			}
			goodSpec, goodBinding, goodSealed := identityFixture(t, a)
			goodSealed = revisionFixture(goodSealed, 2)
			var reads atomic.Int32
			if _, err := s.Retain(context.Background(), goodSpec, goodBinding, goodSealed, countReader{bytes.NewReader(data), &reads}); err != nil {
				t.Fatalf("invalid result still holds its live reservation: %v", err)
			}
		})
	}
}

func TestGitInvalidTamperedMarkerRejected(t *testing.T) {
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
	markerPath := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1), "invalid.json")
	if err := os.WriteFile(markerPath, invalidMarker, 0600); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct {
		label string
		fn    func() error
	}{
		{"Read", func() error { _, e := s.Read(context.Background(), spec, binding, 1); return e }},
		{"Recover", func() error { _, e := s.Recover(context.Background(), spec, binding, 1); return e }},
	} {
		if e := call.fn(); e == nil || errors.Is(e, ErrResultInvalid) {
			t.Fatalf("%s accepted forged invalid.json: %v", call.label, e)
		}
	}
}

func TestGitSignalOrTimeoutIsNotTerminal(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	quote := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "'\\''") + "'" }
	for _, op := range []string{"merge-base", "fsck"} {
		t.Run(op, func(t *testing.T) {
			body := `for arg in "$@"; do
  if [ "$arg" = ` + quote(op) + ` ]; then
    kill -9 $$
  fi
done
exec ` + quote(binary) + ` "$@"`
			wrapper := syntheticBinary(t, body)
			s := fixtureStore(t, wrapper)
			_, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data))
			if err == nil || errors.Is(err, ErrResultInvalid) {
				t.Fatalf("killed git classified as %v", err)
			}
			markerPath := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1), "invalid.json")
			if _, err := os.Stat(markerPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid.json written on killed git: %v", err)
			}
			restarted, err := New(s.root, binary, uint32(os.Geteuid()))
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := restarted.Recover(context.Background(), spec, binding, 1)
			if err != nil {
				t.Fatalf("Recover after killed git failed: %v", err)
			}
			if err := receipt.ValidateFor(spec, binding, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
}
