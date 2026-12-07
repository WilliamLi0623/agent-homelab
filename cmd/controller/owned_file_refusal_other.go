//go:build !linux

package main

// ownedFileRefusalReason: owned-file reads require Linux.
func ownedFileRefusalReason(string, uint32, int64) string {
	return "owned-file checks require Linux"
}
