//go:build !linux

package opsmcp

import "os"

// Deployment trust ownership and no-follow opens require Linux semantics.
func openTrustPath(string, bool) (*os.File, error)    { return nil, ErrInvalidArguments }
func openTrustDirectory(string) (*os.File, error)     { return nil, ErrInvalidArguments }
func sameTrustMetadata(os.FileInfo, os.FileInfo) bool { return false }
