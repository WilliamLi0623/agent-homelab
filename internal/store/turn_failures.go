package store

import (
	"context"
	"fmt"

	"github.com/WilliamLi0623/agent-homelab/internal/workerprotocol"
)

// AttemptTurnFailure is the read-only operator view of an attempt's failed
// worker turn. Code and Detail are enumerated protocol tokens; Detail is
// empty when the worker predates setup details.
type AttemptTurnFailure struct {
	Revision int64
	Code     string
	Detail   string
}

// ListAttemptTurnFailures reads each attempt's failed turn from its stored,
// canonical and trigger-immutable receipt. A failed turn is terminal for its
// attempt, so there is at most one per attempt; every row is revalidated.
func (s *Store) ListAttemptTurnFailures(ctx context.Context, taskID string) (map[string]AttemptTurnFailure, error) {
	if _, err := s.GetTask(ctx, taskID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id,revision FROM execution_turns WHERE task_id=? AND state=? ORDER BY attempt_id,revision`, taskID, workerprotocol.Failed)
	if err != nil {
		return nil, fmt.Errorf("list failed turns: %w", err)
	}
	type key struct {
		attempt  string
		revision int64
	}
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.attempt, &k.revision); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan failed turn: %w", err)
		}
		keys = append(keys, k)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("list failed turns: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate failed turns: %w", err)
	}
	failures := make(map[string]AttemptTurnFailure, len(keys))
	for _, k := range keys {
		turn, err := readExecutionTurn(ctx, s.db, taskID, k.attempt, k.revision)
		if err != nil || turn.Receipt == nil {
			return nil, ErrExecutionProtocol
		}
		failures[k.attempt] = AttemptTurnFailure{Revision: k.revision, Code: turn.Receipt.ErrorCode, Detail: turn.Receipt.ErrorDetail}
	}
	return failures, nil
}
