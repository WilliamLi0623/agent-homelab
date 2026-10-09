package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
)

// PrepareSessionStartup performs only database recovery before request
// admission. It preserves every issuance/receipt and login fence. Mixed-writer
// inspection and its deduplicated events precede all recovery writes.
func (s *Store) PrepareSessionStartup(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		return ErrSessionInvalid
	}
	if err := s.recordStartupForeignWrites(ctx, now); err != nil {
		return err
	}
	if _, err := s.ConvertAllStartupSessionEpochs(ctx, now); err != nil {
		return err
	}
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	type pendingBinding struct {
		id, sessionID, state string
		revision             int64
	}
	rows, err := conn.QueryContext(ctx, `SELECT id,session_id,state,revision FROM session_runtime_bindings WHERE pending_operation!='' ORDER BY id`)
	if err != nil {
		return err
	}
	var pending []pendingBinding
	for rows.Next() {
		var row pendingBinding
		if err := rows.Scan(&row.id, &row.sessionID, &row.state, &row.revision); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	sessionIDs := make(map[string]bool)
	var sessionOrder []string
	for _, row := range pending {
		if row.state != "UNKNOWN" {
			if !validSessionRuntimeTransition(row.state, "UNKNOWN") {
				return fmt.Errorf("invalid pending startup binding state: %w", ErrSessionRuntimeBindingConflict)
			}
			result, err := conn.ExecContext(ctx, `UPDATE session_runtime_bindings SET state='UNKNOWN',revision=revision+1,updated_at=? WHERE id=? AND revision=? AND state=? AND pending_operation!=''`, formatSessionTime(now), row.id, row.revision, row.state)
			if err != nil {
				return err
			}
			if err := requireOneLifecycleRow(result); err != nil {
				return err
			}
		}
		if !sessionIDs[row.sessionID] {
			sessionIDs[row.sessionID] = true
			sessionOrder = append(sessionOrder, row.sessionID)
		}
	}
	for _, sessionID := range sessionOrder {
		tuple, err := readLifecycleTupleConn(ctx, conn, sessionID)
		if err != nil {
			return err
		}
		if _, err := projectSessionTx(ctx, conn, tuple, now); err != nil {
			return err
		}
	}
	if _, err := conn.ExecContext(ctx, `UPDATE session_bootstrap_checkpoints SET status='UNKNOWN' WHERE status='INTENT'`); err != nil {
		return err
	}
	return finish(true)
}

func (s *Store) recordStartupForeignWrites(ctx context.Context, now time.Time) error {
	conn, finish, err := s.beginImmediate(ctx)
	if err != nil {
		return err
	}
	defer finish(false)
	var minWriter int
	if err := conn.QueryRowContext(ctx, `SELECT min_writer_schema FROM session_schema_guard WHERE id=1`).Scan(&minWriter); err != nil {
		return err
	}
	if minWriter != 17 {
		return fmt.Errorf("unsupported minimum Session writer schema %d", minWriter)
	}
	rows, err := conn.QueryContext(ctx, `SELECT 'sessions',id,'',id,'',revision FROM sessions WHERE foreign_write=1
		UNION ALL SELECT 'session_epochs',id,'',session_id,id,revision FROM session_epochs WHERE foreign_write=1
		UNION ALL SELECT 'session_runtime_bindings',id,generation,session_id,epoch_id,revision FROM session_runtime_bindings WHERE foreign_write=1
		UNION ALL SELECT 'session_runtime_replacements',runtime_binding_id,target_generation,session_id,epoch_id,revision FROM session_runtime_replacements WHERE foreign_write=1
		ORDER BY 1,2,3`)
	if err != nil {
		return err
	}
	type record struct {
		Table      string `json:"table"`
		RowID      string `json:"row_id"`
		Generation string `json:"generation,omitempty"`
		SessionID  string `json:"session_id"`
		EpochID    string `json:"epoch_id,omitempty"`
		Revision   int64  `json:"revision"`
	}
	var records []record
	for rows.Next() {
		var row record
		if err := rows.Scan(&row.Table, &row.RowID, &row.Generation, &row.SessionID, &row.EpochID, &row.Revision); err != nil {
			rows.Close()
			return err
		}
		records = append(records, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, row := range records {
		payload, err := json.Marshal(row)
		if err != nil {
			return err
		}
		id := SessionEventID("runtime.foreign_write_quarantined", row.SessionID, row.EpochID, row.Table, row.RowID, row.Generation, strconv.FormatInt(row.Revision, 10))
		var epochID *string
		if row.EpochID != "" {
			epochID = &row.EpochID
		}
		if _, err := insertSessionEventTx(ctx, conn, id, row.SessionID, epochID, "runtime.foreign_write_quarantined", string(payload), now); err != nil {
			return err
		}
	}
	return finish(true)
}
