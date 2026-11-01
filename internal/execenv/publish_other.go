//go:build !linux || (!amd64 && !arm64)

package execenv

import "os"

func (*Tree) Publish(string, string, []byte, FilePolicy) error    { return ErrFile }
func (*Tree) Lock(string, uint32, uint32, bool) (*os.File, error) { return nil, ErrFile }
