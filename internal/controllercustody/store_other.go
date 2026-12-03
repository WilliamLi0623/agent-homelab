//go:build !linux

package controllercustody

import (
	"context"
	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
	"io"
	"os"
)

type Store struct{}

func New(string, string, uint32, ...Limits) (*Store, error) { return nil, ErrCustody }
func (*Store) Retain(context.Context, workerprotocol.Spec, workerprotocol.Binding, workerprotocol.SealedResult, io.Reader) (Receipt, error) {
	return Receipt{}, ErrCustody
}
func (*Store) Read(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64) (Receipt, error) {
	return Receipt{}, ErrCustody
}
func (*Store) Recover(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64) (Receipt, error) {
	return Receipt{}, ErrCustody
}
func (*Store) OpenBundle(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64) (io.ReadCloser, error) {
	return nil, ErrCustody
}
func VerifyBundle(context.Context, string, string, workerprotocol.Artifact, ...Limits) error {
	return ErrCustody
}
func VerifyBundleFile(context.Context, string, *os.File, workerprotocol.Artifact, ...Limits) error {
	return ErrCustody
}
