//go:build linux

package controllercustody

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestStoreReadDiffReturnsAndTruncatesPatch(t *testing.T) {
	t.Parallel()
	binary, _, artifact, data := bundleFixture(t)
	store := fixtureStore(t, binary)
	spec, binding, sealed := identityFixture(t, artifact)

	ctx := context.Background()
	if _, err := store.Retain(ctx, spec, binding, sealed, bytes.NewReader(data)); err != nil {
		t.Fatalf("Retain() error = %v", err)
	}

	diff, err := store.ReadDiff(ctx, spec, binding, sealed.Revision, 64<<10)
	if err != nil {
		t.Fatalf("ReadDiff() error = %v", err)
	}
	if diff.Truncated || diff.CommitSHA != artifact.Result || diff.BaseCommit != artifact.Base || diff.Branch != spec.Branch {
		t.Fatalf("unexpected diff header: %+v", diff)
	}
	if !strings.Contains(diff.Stat, "data.txt") || !strings.Contains(diff.Diff, "+retained result contents") {
		t.Fatalf("unexpected diff contents: stat=%q diff=%q", diff.Stat, diff.Diff)
	}

	// Small byte limit truncates without error and sets Truncated=true.
	clipped, err := store.ReadDiff(ctx, spec, binding, sealed.Revision, 24)
	if err != nil {
		t.Fatalf("ReadDiff(24) error = %v", err)
	}
	if !clipped.Truncated || len(clipped.Diff) != 24 {
		t.Fatalf("clipped = (%v, len=%d), want (truncated=true, len=24)", clipped.Truncated, len(clipped.Diff))
	}
}
