package store

import (
	"context"
	"testing"
)

// Uses the existing entry points, so this RED is an executed admission failure,
// not a missing-interface compiler failure.
func TestCancelledTaskCannotAcquireCapacityOrCreateIntent(t *testing.T) {
	t.Parallel()
	db, spec := protocolFixture(t)
	ctx := context.Background()
	if _, err := db.CancelTask(ctx, spec.TaskID); err != nil {
		t.Fatal(err)
	}
	if _, created, err := db.ClaimCapacity(ctx, CapacityClaimRequest{TaskID: spec.TaskID, AttemptID: spec.AttemptID, Generation: "cancel-generation", Priority: 1}); err == nil || created {
		t.Errorf("cancelled task acquired capacity: created=%v err=%v", created, err)
	}
	if _, created, err := db.BeginExecutionCreate(ctx, spec.TaskID, spec.AttemptID, "k3s", "cancel-job"); err == nil || created {
		t.Errorf("cancelled task acquired create intent: created=%v err=%v", created, err)
	}
}
