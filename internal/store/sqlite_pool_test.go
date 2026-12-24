package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func openPoolStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pool.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, path
}

// markConnection leaves a connection-private TEMP table behind; it stays
// visible exactly as long as the same SQLite connection is reused.
func markConnection(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db.Exec("CREATE TEMP TABLE pool_probe (n INTEGER)"); err != nil {
		t.Fatalf("mark connection: %v", err)
	}
}

func connectionMarked(t *testing.T, s *Store) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM sqlite_temp_master WHERE name = 'pool_probe'").Scan(&n); err != nil {
		t.Fatalf("read connection mark: %v", err)
	}
	return n == 1
}

// requireCleanWriter proves that neither this store nor an independent writer
// is blocked by a transaction left open on a pooled connection.
func requireCleanWriter(t *testing.T, s *Store, path string) {
	t.Helper()
	independent, err := sql.Open("sqlite", path+"?_pragma=busy_timeout%3d50")
	if err != nil {
		t.Fatalf("open independent writer: %v", err)
	}
	defer independent.Close()
	if _, err := independent.Exec("INSERT INTO repositories(id, remote_url, created_at) VALUES ('independent', 'https://example.invalid/r', 'now')"); err != nil {
		t.Fatalf("independent writer is blocked: %v", err)
	}
	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx() after release error = %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback() error = %v", err)
	}
	_, finish, err := s.beginImmediate(context.Background())
	if err != nil {
		t.Fatalf("beginImmediate() after release error = %v", err)
	}
	if err := finish(true); err != nil {
		t.Fatalf("finish() error = %v", err)
	}
}

func TestOpenReusesSQLiteConnection(t *testing.T) {
	s, _ := openPoolStore(t)
	markConnection(t, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i := 0; i < 3; i++ {
		if err := s.RequireTable(ctx, "tasks"); err != nil {
			t.Fatal(err)
		}
		_, finish, err := s.beginImmediate(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := finish(i%2 == 0); err != nil {
			t.Fatal(err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	if !connectionMarked(t, s) {
		t.Fatal("store calls reopened the SQLite connection, want one reused connection")
	}
	var foreignKeys, busyTimeout int
	if err := s.db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatal(err)
	}
	if foreignKeys != 1 || busyTimeout != 5000 {
		t.Fatalf("reused connection has foreign_keys=%d busy_timeout=%d, want 1 and 5000", foreignKeys, busyTimeout)
	}
}

// A connection released while its transaction is still open (for example
// because ROLLBACK failed or never ran) must be closed, not pooled.
func TestPoolDiscardsConnectionWithOpenTransaction(t *testing.T) {
	for _, begin := range []string{"BEGIN", "BEGIN IMMEDIATE"} {
		t.Run(begin, func(t *testing.T) {
			s, path := openPoolStore(t)
			markConnection(t, s)
			conn, err := s.db.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := conn.ExecContext(context.Background(), begin); err != nil {
				t.Fatal(err)
			}
			var n int
			if err := conn.QueryRowContext(context.Background(), "SELECT COUNT(*) FROM repositories").Scan(&n); err != nil {
				t.Fatal(err)
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			if connectionMarked(t, s) {
				t.Fatal("connection released inside a transaction was pooled")
			}
			requireCleanWriter(t, s, path)
		})
	}
}

// SQLite keeps the transaction open when COMMIT fails with SQLITE_BUSY, while
// database/sql considers the Tx finished and releases its connection.
func TestPoolDiscardsConnectionAfterBusyCommit(t *testing.T) {
	s, path := openPoolStore(t)
	reader, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	rows, err := reader.Query("SELECT version FROM schema_migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("independent reader has no row: %v", rows.Err())
	}

	tx, err := s.db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("PRAGMA busy_timeout=50"); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO repositories(id, remote_url, created_at) VALUES ('uncommitted', 'https://example.invalid/r', 'now')"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err == nil {
		t.Fatal("Commit() succeeded while an independent reader held its lock")
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	requireCleanWriter(t, s, path)
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM repositories WHERE id = 'uncommitted'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("a failed COMMIT became durable through connection reuse")
	}
}

// The driver delivers a context cancellation as sqlite3_interrupt from another
// goroutine, possibly after the statement returned. A connection that ran a
// statement under a cancelled context must not serve an unrelated caller.
func TestPoolDiscardsConnectionAfterCancelledStatement(t *testing.T) {
	const endless = "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT COUNT(*) FROM c"
	run := map[string]func(context.Context, *Store) error{
		"exec": func(ctx context.Context, s *Store) error {
			_, err := s.db.ExecContext(ctx, endless)
			return err
		},
		"query": func(ctx context.Context, s *Store) error {
			var n int
			return s.db.QueryRowContext(ctx, endless).Scan(&n)
		},
		"beginImmediate": func(ctx context.Context, s *Store) error {
			conn, finish, err := s.beginImmediate(ctx)
			if err != nil {
				return err
			}
			_, _ = conn.ExecContext(ctx, endless)
			return finish(true)
		},
		"tx": func(ctx context.Context, s *Store) error {
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback() }()
			_, err = tx.ExecContext(ctx, endless)
			return err
		},
	}
	for name, call := range run {
		t.Run(name, func(t *testing.T) {
			s, path := openPoolStore(t)
			markConnection(t, s)
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if err := call(ctx, s); err == nil {
				t.Fatal("cancelled call succeeded")
			}
			if connectionMarked(t, s) {
				t.Fatal("connection of a cancelled statement was pooled")
			}
			requireCleanWriter(t, s, path)
		})
	}
}

// Ping runs a statement too, so its context follows the same rule.
func TestPoolDiscardsConnectionAfterCancelledPing(t *testing.T) {
	s, path := openPoolStore(t)
	markConnection(t, s)
	if err := s.db.PingContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !connectionMarked(t, s) {
		t.Fatal("a completed ping reopened the SQLite connection")
	}
	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// The outcome is a race between the statement and the interrupt.
	_ = conn.PingContext(ctx)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if connectionMarked(t, s) {
		t.Fatal("connection of a cancelled ping was pooled")
	}
	requireCleanWriter(t, s, path)
}
