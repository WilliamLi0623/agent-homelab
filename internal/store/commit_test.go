package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"strings"
	"testing"
	"time"
)

func insertCommitProbe(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO repositories(id, remote_url, created_at) VALUES ('commit-probe', 'https://example.invalid/r', 'now')")
	return err
}

func requireCommitProbeRows(t *testing.T, s *Store, want int) {
	t.Helper()
	var got int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM repositories WHERE id = 'commit-probe'").Scan(&got); err != nil {
		t.Fatalf("count probe rows: %v", err)
	}
	if got != want {
		t.Fatalf("probe rows = %d, want %d", got, want)
	}
}

// awaitTxRollback returns once database/sql has rolled back the transaction
// whose context ended. The transaction holds the store's only connection and
// Tx.rollback releases it as its last step, after it marked the transaction
// done, so getting the connection proves that Commit now finds ErrTxDone.
func awaitTxRollback(t *testing.T, s *Store, tx *sql.Tx) {
	t.Helper()
	if open := s.db.Stats().MaxOpenConnections; open != 1 {
		t.Fatalf("store allows %d connections; this wait needs exactly 1", open)
	}
	// The limit only turns a connection that is never released into a failure.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatalf("wait for the rollback: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatalf("release connection: %v", err)
	}
	if err := tx.Commit(); err != sql.ErrTxDone {
		t.Fatalf("plain Commit() after the rollback = %v, want sql.ErrTxDone", err)
	}
}

func TestCommitTxReportsCanceledContext(t *testing.T) {
	s, _ := openPoolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx() error = %v", err)
	}
	if err := insertCommitProbe(ctx, tx); err != nil {
		t.Fatalf("insert probe: %v", err)
	}
	cancel()
	awaitTxRollback(t, s, tx)
	if err := commitTx(ctx, tx); !errors.Is(err, context.Canceled) {
		t.Fatalf("commitTx() = %v, want context.Canceled", err)
	}
	requireCommitProbeRows(t, s, 0)
}

func TestCommitTxReportsExceededDeadline(t *testing.T) {
	s, _ := openPoolStore(t)
	// The write must finish before the deadline; on a machine too slow for
	// that, try again with twice the time.
	for timeout := 20 * time.Millisecond; ; timeout *= 2 {
		if timeout > time.Minute {
			t.Fatal("the write never finished before its deadline")
		}
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		tx, err := s.db.BeginTx(ctx, nil)
		if err == nil {
			err = insertCommitProbe(ctx, tx)
		}
		if err != nil {
			if ctx.Err() == nil {
				t.Fatalf("write probe: %v", err)
			}
			if tx != nil {
				_ = tx.Rollback()
			}
			continue
		}
		<-ctx.Done()
		awaitTxRollback(t, s, tx)
		if err := commitTx(ctx, tx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("commitTx() = %v, want context.DeadlineExceeded", err)
		}
		requireCommitProbeRows(t, s, 0)
		return
	}
}

func TestCommitTxCommitsWithLiveContext(t *testing.T) {
	s, _ := openPoolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx() error = %v", err)
	}
	if err := insertCommitProbe(ctx, tx); err != nil {
		t.Fatalf("insert probe: %v", err)
	}
	if err := commitTx(ctx, tx); err != nil {
		t.Fatalf("commitTx() = %v, want nil", err)
	}
	requireCommitProbeRows(t, s, 1)
}

func TestCommitTxKeepsTxDoneWithLiveContext(t *testing.T) {
	s, _ := openPoolStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx() error = %v", err)
	}
	if err := insertCommitProbe(ctx, tx); err != nil {
		t.Fatalf("insert probe: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback() error = %v", err)
	}
	err = commitTx(ctx, tx)
	if !errors.Is(err, sql.ErrTxDone) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("commitTx() = %v, want only sql.ErrTxDone", err)
	}
	requireCommitProbeRows(t, s, 0)
}

// Only the pair of sql.ErrTxDone and an ended context is translated. The
// transactions here outlive the context given to commitTx, which stands for a
// context that ends while COMMIT is already running.
func TestCommitTxKeepsOtherResultsWithEndedContext(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("successful commit", func(t *testing.T) {
		s, _ := openPoolStore(t)
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("BeginTx() error = %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := insertCommitProbe(context.Background(), tx); err != nil {
			t.Fatalf("insert probe: %v", err)
		}
		if err := commitTx(ended, tx); err != nil {
			t.Fatalf("commitTx() = %v, want nil", err)
		}
		requireCommitProbeRows(t, s, 1)
	})

	t.Run("failed commit", func(t *testing.T) {
		s, _ := openPoolStore(t)
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("BeginTx() error = %v", err)
		}
		defer func() { _ = tx.Rollback() }()
		if err := insertCommitProbe(context.Background(), tx); err != nil {
			t.Fatalf("insert probe: %v", err)
		}
		for _, statement := range []string{
			"PRAGMA defer_foreign_keys = ON",
			"INSERT INTO session_events(id, session_id, event_type, payload_json, created_at) VALUES ('commit-probe', 'missing', 'probe', '{}', 'now')",
		} {
			if _, err := tx.Exec(statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		err = commitTx(ended, tx)
		if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") || errors.Is(err, context.Canceled) {
			t.Fatalf("commitTx() = %v, want only the foreign key failure", err)
		}
		requireCommitProbeRows(t, s, 0)
	})
}

// directCommits lists every use of a method or field named Commit in file,
// called or taken as a value, outside the package function commitTx. It needs
// no type information because the package has no other use of that name: the
// driver wrapper in sqlite.go passes driver.Tx through without calling it.
func directCommits(fset *token.FileSet, file *ast.File) []string {
	var found []string
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == "commitTx" {
			continue
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "Commit" {
				position := fset.Position(selector.Sel.Pos())
				found = append(found, fmt.Sprintf("%s:%d", position.Filename, position.Line))
			}
			return true
		})
	}
	return found
}

// foreignCommitContexts lists every commitTx call whose context is not the
// expression given to the last BeginTx before it in the same function, or is a
// variable assigned again since then.
func foreignCommitContexts(fset *token.FileSet, file *ast.File) []string {
	var found []string
	for _, declaration := range file.Decls {
		begun := ""
		ast.Inspect(declaration, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				for _, target := range node.Lhs {
					if types.ExprString(target) == begun {
						begun = ""
					}
				}
			case *ast.CallExpr:
				if len(node.Args) == 0 {
					return true
				}
				argument := types.ExprString(node.Args[0])
				if selector, ok := node.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "BeginTx" {
					begun = argument
				}
				if function, ok := node.Fun.(*ast.Ident); ok && function.Name == "commitTx" && argument != begun {
					position := fset.Position(node.Pos())
					found = append(found, fmt.Sprintf("%s:%d", position.Filename, position.Line))
				}
			}
			return true
		})
	}
	return found
}

func TestStoreCommitsOnlyThroughCommitTx(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	helpers := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == "commitTx" {
				helpers++
			}
		}
		for _, position := range directCommits(fset, file) {
			t.Errorf("%s commits a transaction directly; use commitTx with the transaction's own context", position)
		}
		for _, position := range foreignCommitContexts(fset, file) {
			t.Errorf("%s calls commitTx with a context other than the one its transaction was begun with", position)
		}
	}
	if helpers != 1 {
		t.Errorf("found %d commitTx helpers, want 1", helpers)
	}
}

func TestDirectCommitsFindsCallsAndMethodValues(t *testing.T) {
	const source = `package p
func commitTx() { tx.Commit() }
func (s *Store) commitTx() { tx.Commit() }
func call() { if err := tx.Commit(); err != nil { return } }
func value() { finish := tx.Commit; finish() }
func fine() { commitTx(ctx, tx); tx.Rollback() }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(directCommits(fset, file), " "); got != "p.go:3 p.go:4 p.go:5" {
		t.Fatalf("directCommits() = %q", got)
	}
}

func TestForeignCommitContextsFindsOtherContexts(t *testing.T) {
	const source = `package p
func same() { tx, _ := db.BeginTx(ctx, nil); if a { commitTx(ctx, tx) }; commitTx(ctx, tx) }
func derivedBefore() { ctx := with(ctx); tx, _ := db.BeginTx(ctx, nil); commitTx(ctx, tx) }
func background() { tx, _ := db.BeginTx(ctx, nil); commitTx(context.Background(), tx) }
func derived() { tx, _ := db.BeginTx(ctx, nil); commitTx(context.WithoutCancel(ctx), tx) }
func assignedAgain() { tx, _ := db.BeginTx(ctx, nil); ctx := with(ctx); commitTx(ctx, tx) }
func notBegunHere() { commitTx(ctx, tx) }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "p.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(foreignCommitContexts(fset, file), " "); got != "p.go:4 p.go:5 p.go:6 p.go:7" {
		t.Fatalf("foreignCommitContexts() = %q", got)
	}
}
