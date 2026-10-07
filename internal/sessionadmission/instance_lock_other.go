//go:build !linux

package sessionadmission

// Unsupported hosts cannot self-attest the Controller single-process fence.
func AcquireInstanceLock(string) (*InstanceLock, error) { return nil, ErrInstanceLockUnsupported }
