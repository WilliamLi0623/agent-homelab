//go:build !linux

package workerartifact

import (
	"context"
	"errors"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"os"
)

var ErrStorage = errors.New("worker artifact unavailable")
var ErrMissing = errors.New("worker artifact missing")

type Storage struct{}

func Open(string, string) (*Storage, error)             { return nil, ErrStorage }
func (*Storage) Close() error                           { return nil }
func (*Storage) Names() ([]string, error)               { return nil, ErrStorage }
func (*Storage) Read(string, int64) ([]byte, error)     { return nil, ErrStorage }
func (*Storage) Create(string, []byte) error            { return ErrStorage }
func (*Storage) Bundle(string, int64) (*os.File, error) { return nil, ErrStorage }
func (*Storage) Export(context.Context, string, string, workerprotocol.Artifact) (workerprotocol.Artifact, error) {
	return workerprotocol.Artifact{}, ErrStorage
}
func ReadOwnedFile(string, uint32, int64) ([]byte, error) { return nil, ErrStorage }
