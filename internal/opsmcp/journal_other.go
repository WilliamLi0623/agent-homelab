//go:build !linux

package opsmcp

import "os"

// Local execution is Linux-only; unsupported lock semantics fail closed.
func openLocked(string) (*os.File, error)           { return nil, ErrInvalidArguments }
func openJournal(string) (*os.File, error)          { return nil, ErrInvalidArguments }
func createLocked(string) (*os.File, error)         { return nil, ErrInvalidArguments }
func sameLockPath(*os.File) error                   { return ErrInvalidArguments }
func lockIdentity(*os.File) (uint64, uint64, error) { return 0, 0, ErrInvalidArguments }
