//go:build linux

package sessionadmission

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInstanceAdmissionAuthorityRejectsForeignStaleAndCopiedLeases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "authority.sqlite")
	lock, err := AcquireInstanceLock(path)
	if err != nil {
		t.Fatal(err)
	}
	registry := lock.AdmissionRegistry()
	if registry == nil {
		t.Fatal("acquired lock lacks its registry")
	}
	lease, err := registry.TryAcquire("session", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if !lock.OwnsLeaseForDatabase(lease, path) {
		t.Fatal("genuine held lease rejected")
	}
	if !lock.OwnsEpochLeaseForDatabase(lease, path, "session", "epoch") ||
		lock.OwnsEpochLeaseForDatabase(lease, path, "other-session", "epoch") ||
		lock.OwnsEpochLeaseForDatabase(lease, path, "session", "other-epoch") {
		t.Fatal("instance authority did not bind the exact epoch key")
	}
	alias := filepath.Join(t.TempDir(), "alias.sqlite")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	if !lock.OwnsLeaseForDatabase(lease, alias) {
		t.Fatal("same database inode rejected")
	}
	other := filepath.Join(t.TempDir(), "other.sqlite")
	if err := os.WriteFile(other, nil, 0600); err != nil {
		t.Fatal(err)
	}
	foreign, err := NewRegistry().TryAcquire("session", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Release()
	copiedLease := *lease
	copiedLock := *lock
	if lock.OwnsLeaseForDatabase(foreign, path) || lock.OwnsLeaseForDatabase(&copiedLease, path) || lock.OwnsLeaseForDatabase(lease, other) || copiedLock.AdmissionRegistry() != nil {
		t.Fatal("foreign/copy/wrong-database authority accepted")
	}
	lease.Release()
	successor, err := registry.TryAcquire("session", "epoch")
	if err != nil {
		t.Fatal(err)
	}
	defer successor.Release()
	if lock.OwnsLeaseForDatabase(lease, path) || !lock.OwnsLeaseForDatabase(successor, path) {
		t.Fatal("stale lease escaped pointer-identity check")
	}
}
