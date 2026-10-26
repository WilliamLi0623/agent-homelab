//go:build !linux

package opsmcp

import "os"

func openInitializationDirectory(string) (*os.File, string, error) {
	return nil, "", ErrInvalidArguments
}
