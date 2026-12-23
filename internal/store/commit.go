package store

import (
	"context"
	"database/sql"
	"errors"
)

// commitTx commits tx; ctx must be the context tx was begun with. database/sql
// rolls a transaction back as soon as its context ends, and Commit then reports
// only sql.ErrTxDone if that rollback came first. Nothing was committed in that
// case, so commitTx returns the context's own error, as any earlier statement
// would, and callers can tell a deadline or cancellation from a store failure.
func commitTx(ctx context.Context, tx *sql.Tx) error {
	err := tx.Commit()
	if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
