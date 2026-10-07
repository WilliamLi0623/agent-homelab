package sessionadmission

import (
	"errors"
	"os"
	"sync"
)

var ErrInstanceBusy = errors.New("Controller instance lock is held")
var ErrInstanceLockUnsupported = errors.New("Controller instance lock requires Linux")

// InstanceLock records a genuinely acquired lock. Zero values convey no
// authority, and this primitive does not enable E5 by itself.
type InstanceLock struct {
	file         *os.File
	databaseFile *os.File
	databasePath string
	registry     *Registry
}

// AdmissionRegistry returns the registry created by this genuinely acquired
// lifetime lock. Zero and copied lock values cannot supply authority.
func (l *InstanceLock) AdmissionRegistry() *Registry {
	if l == nil {
		return nil
	}
	lifetimeLocks.Lock()
	defer lifetimeLocks.Unlock()
	for _, held := range lifetimeLocks.held {
		if held == l && l.file != nil && l.databaseFile != nil {
			return l.registry
		}
	}
	return nil
}

// OwnsLeaseForDatabase verifies actual lock and live lease provenance. It is
// not a Stop receipt and cannot by itself authorize E5 or clear a login fence.
func (l *InstanceLock) OwnsLeaseForDatabase(lease *Lease, databasePath string) bool {
	registry := l.AdmissionRegistry()
	if registry == nil || lease == nil || lease.registry != registry {
		return false
	}
	locked, err := l.databaseFile.Stat()
	if err != nil {
		return false
	}
	actual, err := os.Stat(databasePath)
	if err != nil || !os.SameFile(locked, actual) {
		return false
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	return registry.slots[lease.key] == lease
}

// OwnsEpochLeaseForDatabase additionally binds the live lease to the exact
// Session epoch whose sender is being fenced. It is not a Stop receipt.
func (l *InstanceLock) OwnsEpochLeaseForDatabase(lease *Lease, databasePath, sessionID, epochID string) bool {
	return lease != nil && lease.key == (epochKey{sessionID, epochID}) &&
		l.OwnsLeaseForDatabase(lease, databasePath)
}

// Retain acquired descriptors even if callers discard their returned handle.
// A garbage-collection finalizer must never revoke the single-process fence.
var lifetimeLocks struct {
	sync.Mutex
	held []*InstanceLock
}
