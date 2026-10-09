//go:build !unix

package mcp

import "os"

// openPrincipalsFile is the portable fallback; the gateway runs on Linux, where
// principals_open_unix.go applies.
func openPrincipalsFile(path string) (*os.File, error) { return os.Open(path) }
