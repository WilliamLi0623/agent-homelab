//go:build linux

package k3s

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/WilliamLi0623/agent-homelab/internal/controllercustody"
	"github.com/WilliamLi0623/agent-homelab/internal/domain"
)

// A sealed result whose bytes were never retained is lost with its Pod: the
// attempt fails instead of waiting for a download that cannot happen. A transfer
// that broke off retained nothing either.
func TestSealedResultWithoutLocalBytesFailsOnPlatformTerminalJob(t *testing.T) {
	t.Parallel()
	t.Run("no-transfer", func(t *testing.T) { sealedResultWithoutLocalBytes(t, false) })
	t.Run("interrupted-transfer", func(t *testing.T) { sealedResultWithoutLocalBytes(t, true) })
}

func sealedResultWithoutLocalBytes(t *testing.T, interrupted bool) {
	ctx := context.Background()
	c, db, _, in, p := terminalFixture(t, true)
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	objects, err := controllercustody.New(root, "/usr/bin/git", uint32(os.Geteuid()))
	if err != nil {
		t.Fatal(err)
	}
	c.objects = objects
	sealed := sealTerminalResult(t, db, in)
	if interrupted {
		if _, err := objects.Retain(ctx, in.Spec, in.Binding, sealed, strings.NewReader("cut")); err == nil {
			t.Fatal("interrupted transfer was retained")
		}
		if _, err := objects.Read(ctx, in.Spec, in.Binding, 1); err == nil || errors.Is(err, os.ErrNotExist) {
			t.Fatal("fixture has no interrupted key", err)
		}
	}
	job, err := c.Observe(ctx, in.Spec.TaskID, in.Spec.AttemptID)
	if err != nil || job.State != JobFailed || p.count("/proxy/") != 0 {
		t.Fatalf("job=%+v err=%v calls=%v", job, err, p.calls)
	}
	if a, task := terminalAttempt(t, db, in); a != domain.AttemptExecutionFailed || task != domain.TaskFailed {
		t.Fatalf("attempt=%s task=%s", a, task)
	}
}
