//go:build !linux

package opsmcp

import "os"

// Local execution is Linux-only; unsupported lock semantics fail closed.
func openLocked(string) (*os.File, error)  { return nil, ErrInvalidArguments }
func openJournal(string) (*os.File, error) { return nil, ErrInvalidArguments }
