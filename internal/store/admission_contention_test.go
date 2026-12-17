package store

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Another connection holds an uncommitted terminal-fence update (the RELEASED
// settlement) for about 800 ms while an operation is admitted on the same
// handle. Admission must wait for that writer like any other write and then
// return the definite terminal refusal, never SQLITE_BUSY: a generic error
// would turn an unsent message into an unknown delivery. Synthetic data only.
func TestAdmissionWaitsForAConcurrentTerminalFenceWriter(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"operation", "observation"} {
		t.Run(call, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "contention.sqlite")
			db, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.db.Exec(`INSERT INTO task_attempts(id,task_id,attempt_number,model_profile,state,created_at) VALUES ('attempt-1','task-1',1,'worker','RUNNING','2026-10-09T00:00:00Z')`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.db.Exec(`INSERT INTO execution_handles(id,attempt_id,executor,external_id,state,op_id,op_kind) VALUES ('handle-1','attempt-1','k3s','job-1','RUNNING','','')`); err != nil {
				t.Fatal(err)
			}
			raw, err := openRawSQLite(t, path)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			held := make(chan struct{})
			done := make(chan error, 1)
			go func() {
				tx, err := raw.BeginTx(ctx, nil)
				if err != nil {
					done <- err
					close(held)
					return
				}
				if _, err := tx.Exec(`UPDATE execution_handles SET state='RELEASED' WHERE id='handle-1'`); err != nil {
					_ = tx.Rollback()
					done <- err
					close(held)
					return
				}
				close(held)
				time.Sleep(800 * time.Millisecond)
				done <- tx.Commit()
			}()
			<-held
			started := time.Now()
			if call == "operation" {
				op, err := db.BeginExecutionOperation(ctx, "job-1", ExecutionOperationMessage, "RUNNING")
				if op != "" || !errors.Is(err, ErrExecutionReleased) {
					t.Fatalf("admission under a concurrent terminal writer: op=%q err=%v after %v", op, err, time.Since(started))
				}
			} else {
				err := db.UpdateExecutionHandleStateIf(ctx, "job-1", "RUNNING", "SUCCEEDED")
				if err == nil || isBusy(err) {
					t.Fatalf("observation under a concurrent terminal writer: err=%v after %v", err, time.Since(started))
				}
			}
			if err := <-done; err != nil {
				t.Fatalf("terminal writer: %v", err)
			}
			if h, err := db.GetExecutionHandle(ctx, "attempt-1"); err != nil || h.State != ExecutionHandleReleased || h.OperationID != "" {
				t.Fatalf("terminal fence lost: %+v %v", h, err)
			}
		})
	}
}

func isBusy(err error) bool {
	message := strings.ToLower(fmt.Sprint(err))
	return strings.Contains(message, "sqlite_busy") || strings.Contains(message, "database is locked")
}
