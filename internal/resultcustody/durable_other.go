//go:build !linux

package resultcustody

// Production custody requires Linux descriptor-relative filesystem operations.
func NewDurableFilesystem(string) (Storage, error) { return nil, ErrCustody }
