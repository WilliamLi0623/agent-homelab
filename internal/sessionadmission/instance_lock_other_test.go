//go:build !linux

package sessionadmission

import (
	"errors"
	"testing"
)

func TestUnsupportedHostCannotClaimInstanceFence(t *testing.T) {
	lock, err := AcquireInstanceLock("controller.sqlite")
	if lock != nil || !errors.Is(err, ErrInstanceLockUnsupported) {
		t.Fatalf("unsupported host claimed lock: %v, %v", lock, err)
	}
}
