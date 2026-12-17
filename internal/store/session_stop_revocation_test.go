package store

import (
	"context"
	"errors"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/sessionadmission"
)

func TestStopRevocationRejectsSelfAttestedAuthorityBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, before := lifecycleEpochFixture(t, "stop-authority-zero")
	authority, ok := any(s).(interface {
		PrepareSessionStopRevocation(context.Context, *sessionadmission.InstanceLock, *sessionadmission.Lease, string, string) error
	})
	if !ok {
		t.Fatal("missing genuine Stop revocation capture API")
	}
	lease, err := sessionadmission.NewRegistry().TryAcquire(before.Session.ID, before.Epoch.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	for _, lock := range []*sessionadmission.InstanceLock{nil, {}} {
		if err := authority.PrepareSessionStopRevocation(ctx, lock, lease, before.Session.ID, before.Epoch.ID); !errors.Is(err, sessionadmission.ErrRevocationInvalid) {
			t.Fatalf("self-attested Stop authority accepted: %v", err)
		}
	}
	after, err := s.ReadLifecycleTuple(ctx, before.Session.ID)
	if err != nil || after != before {
		t.Fatalf("rejected authority changed tuple: %+v %v", after, err)
	}
}
