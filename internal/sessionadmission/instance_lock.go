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
}

// Retain acquired descriptors even if callers discard their returned handle.
// A garbage-collection finalizer must never revoke the single-process fence.
var lifetimeLocks struct {
	sync.Mutex
	held []*InstanceLock
}
