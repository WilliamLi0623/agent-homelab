//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
)

// Review item 1 (reviewer probe TestRvResultInvalidAfterLimitChange): verified,
// settled custody stays readable when the configured limits are lowered later.
func TestSettledCustodySurvivesLoweredLimits(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	s := fixtureStore(t, binary)
	receipt, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	for name, lowered := range map[string]Limits{"objects": {MaxObjects: 1}, "expanded": {MaxExpandedBytes: 32}} {
		t.Run(name, func(t *testing.T) {
			tight, err := New(s.root, binary, uint32(os.Geteuid()), lowered)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := tight.Read(context.Background(), spec, binding, 1); err != nil || got != receipt {
				t.Fatalf("settled custody refused after limits were lowered: %v", err)
			}
			if _, err := tight.OpenBundle(context.Background(), spec, binding, 1); err != nil {
				t.Fatal(err)
			}
		})
	}
	// A key settled before limits were recorded (earlier versions) reads back
	// under the package ceilings, not under lowered configuration.
	if err := os.Remove(filepath.Join(s.root, keyFor(binding.SpecSHA256, 1), "limits.json")); err != nil {
		t.Fatal(err)
	}
	tight, err := New(s.root, binary, uint32(os.Geteuid()), Limits{MaxObjects: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tight.Read(context.Background(), spec, binding, 1); err != nil {
		t.Fatalf("legacy settled custody refused after limits were lowered: %v", err)
	}
}

// The limits recorded with an unsettled result (at its first intent) decide
// its verdict; configuration changed later does not.
func TestRecordedLimitsDecideTheVerdict(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	spec, binding, sealed := identityFixture(t, a)
	// Recorded under defaults, completed under a lowered configuration.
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
	tight, err := New(s.root, binary, uint32(os.Geteuid()), Limits{MaxObjects: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tight.Recover(context.Background(), spec, binding, 1); err != nil {
		t.Fatalf("recorded limits not applied: %v", err)
	}
	// Recorded under a limit the bundle exceeds: terminal, and raising the
	// configuration later does not change it.
	strict := fixtureStore(t, binary, Limits{MaxObjects: 1})
	if _, err := strict.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(data)); !errors.Is(err, ErrResultInvalid) {
		t.Fatalf("bundle beyond its recorded limits: %v", err)
	}
	relaxed, err := New(strict.root, binary, uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := relaxed.Recover(context.Background(), spec, binding, 1); !errors.Is(err, ErrResultInvalid) {
		t.Fatalf("verdict changed with configuration: %v", err)
	}
}

// Review item 1: a read error during inspection is a retryable failure, never
// a terminal verdict, and leaves no terminal marker behind.
func TestInjectedReadErrorIsNotTerminal(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	invalid := append(append([]byte(nil), data...), []byte("extra")...)
	_, bad := alteredBundle(t, invalid, a)
	for name, input := range map[string]struct {
		artifact []byte
		valid    bool
	}{"valid": {data, true}, "invalid": {invalid, false}} {
		t.Run(name, func(t *testing.T) {
			artifact := a
			if !input.valid {
				artifact = bad
			}
			spec, binding, sealed := identityFixture(t, artifact)
			s := fixtureStore(t, binary)
			s.readFault = func() error { return syscall.EIO }
			_, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(input.artifact))
			if err == nil || errors.Is(err, ErrResultInvalid) || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("read error classified as %v", err)
			}
			for _, call := range []func() error{
				func() error { _, e := s.Recover(context.Background(), spec, binding, 1); return e },
				func() error {
					_, e := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(input.artifact))
					return e
				},
			} {
				if e := call(); e == nil || errors.Is(e, ErrResultInvalid) {
					t.Fatalf("read error classified as %v", e)
				}
			}
			if _, err := os.Stat(filepath.Join(s.root, keyFor(binding.SpecSHA256, 1), "invalid.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("terminal marker written after a read error")
			}
			s.readFault = nil
			_, err = s.Recover(context.Background(), spec, binding, 1)
			if input.valid && err != nil || !input.valid && !errors.Is(err, ErrResultInvalid) {
				t.Fatalf("after the read error cleared: %v", err)
			}
		})
	}
}

// Review item 2 (custody half): the terminal verdict is recorded durably and
// settles the key, so it stops holding a live worst-case reservation. The
// invalid bundle stays for diagnostics; nothing is deleted.
func TestInvalidResultReleasesItsLiveReservation(t *testing.T) {
	t.Parallel()
	binary, _, a, data := bundleFixture(t)
	invalid := append(append([]byte(nil), data...), []byte("extra")...)
	_, bad := alteredBundle(t, invalid, a)
	spec, binding, sealed := identityFixture(t, bad)
	limits, _ := limitsFor([]Limits{{RetainedQuotaBytes: 1 << 20}})
	limits.QuotaBytes = reservation(limits)
	s := fixtureStore(t, binary, limits)
	for _, stage := range []string{"invalid.json:file_synced", "invalid.json:dir_synced", ""} {
		s.fault = func(at string) error {
			if stage != "" && at == stage {
				return syscall.EIO
			}
			return nil
		}
		if _, err := s.Retain(context.Background(), spec, binding, sealed, bytes.NewReader(invalid)); err == nil {
			t.Fatal("invalid result accepted")
		}
	}
	s.fault = nil
	key := filepath.Join(s.root, keyFor(binding.SpecSHA256, 1))
	if _, err := os.Stat(filepath.Join(key, "invalid.json")); err != nil {
		t.Fatal("terminal verdict not recorded", err)
	}
	if _, err := os.Stat(filepath.Join(key, "receipt.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("invalid result marked complete")
	}
	assertRetainedBytes(t, s, binding, 1, invalid)
	for _, call := range []func() error{
		func() error { _, e := s.Read(context.Background(), spec, binding, 1); return e },
		func() error { _, e := s.Recover(context.Background(), spec, binding, 1); return e },
	} {
		if e := call(); !errors.Is(e, ErrResultInvalid) {
			t.Fatalf("recorded verdict not reported: %v", e)
		}
	}
	// The live reservation is free for another result.
	goodSpec, goodBinding, goodSealed := identityFixture(t, a)
	goodSealed = revisionFixture(goodSealed, 2)
	var reads atomic.Int32
	if _, err := s.Retain(context.Background(), goodSpec, goodBinding, goodSealed, countReader{bytes.NewReader(data), &reads}); err != nil {
		t.Fatalf("invalid result still holds its live reservation: %v", err)
	}
}
