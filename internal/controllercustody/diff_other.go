//go:build !linux

package controllercustody

import (
	"context"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// ReadDiff requires Linux fd-anchored custody storage.
func (s *Store) ReadDiff(context.Context, workerprotocol.Spec, workerprotocol.Binding, int64, int) (AttemptDiff, error) {
	return AttemptDiff{}, ErrCustody
}
