//go:build !linux

package execenv

import "os"

type FilePolicy struct {
	UID, GID uint32
	Mode     uint32
	MaxBytes int64
}
type Tree struct{}
type File struct{}

func OpenRoot(uint32) (*Tree, error) { return nil, ErrFile }
func NewTree(root *os.File, _ uint32) (*Tree, error) {
	if root != nil {
		root.Close()
	}
	return nil, ErrFile
}
func (*Tree) Close() error                                        { return nil }
func (*Tree) OpenFile(string, FilePolicy) (*File, []byte, error)  { return nil, nil, ErrFile }
func (*Tree) CheckDirectory(string, uint32, uint32, uint32) error { return ErrFile }
func (*File) Fd() uintptr                                         { return ^uintptr(0) }
func (*File) Close() error                                        { return nil }
func (*File) Revalidate() error                                   { return ErrFile }
func (*File) Metadata() Metadata                                  { return Metadata{} }
