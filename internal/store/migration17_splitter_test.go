package store

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestMigration17_Splitter_SingleStatements(t *testing.T) {
	t.Parallel()
	input := `
		SELECT 1;
		CREATE TABLE example (id INTEGER PRIMARY KEY, name TEXT);
	`
	stmts, err := splitSQL(input)
	if err != nil {
		t.Fatalf("splitSQL() error = %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("len(stmts) = %d, want 2", len(stmts))
	}
	if stmts[0] != "SELECT 1" {
		t.Errorf("stmts[0] = %q, want %q", stmts[0], "SELECT 1")
	}
	if stmts[1] != "CREATE TABLE example (id INTEGER PRIMARY KEY, name TEXT)" {
		t.Errorf("stmts[1] = %q, want %q", stmts[1], "CREATE TABLE example (id INTEGER PRIMARY KEY, name TEXT)")
	}
}

func TestMigration17_Splitter_TriggerMultiStatementBody(t *testing.T) {
	t.Parallel()
	input := `
		CREATE TRIGGER audit_log AFTER INSERT ON users
		BEGIN
			INSERT INTO logs (action, user_id) VALUES ('insert', NEW.id);
			UPDATE metrics SET insert_count = insert_count + 1;
			DELETE FROM staging WHERE id = NEW.id;
		END;
	`
	stmts, err := splitSQL(input)
	if err != nil {
		t.Fatalf("splitSQL() error = %v", err)
	}
	if len(stmts) != 1 {
		t.Fatalf("len(stmts) = %d, want 1; got: %#v", len(stmts), stmts)
	}
	wantPrefix := "CREATE TRIGGER audit_log AFTER INSERT ON users"
	if !strings.HasPrefix(stmts[0], wantPrefix) {
		t.Errorf("expected trigger statement prefix %q, got %q", wantPrefix, stmts[0])
	}
	wantSuffix := "END"
	if !strings.HasSuffix(stmts[0], wantSuffix) {
		t.Errorf("expected trigger statement suffix %q, got %q", wantSuffix, stmts[0])
	}

	caseInput := `
		CREATE TRIGGER update_status AFTER UPDATE ON tasks
		BEGIN
			UPDATE tasks SET category = CASE WHEN NEW.priority > 5 THEN 'high' ELSE 'normal' END WHERE id = NEW.id;
		END;
	`
	caseStmts, err := splitSQL(caseInput)
	if err != nil {
		t.Fatalf("splitSQL(case) error = %v", err)
	}
	if len(caseStmts) != 1 {
		t.Fatalf("len(caseStmts) = %d, want 1; got: %#v", len(caseStmts), caseStmts)
	}
}

func TestMigration17_Splitter_Comments(t *testing.T) {
	t.Parallel()
	input := `
		-- Top level comment line 1
		-- Top level comment line 2
		ALTER TABLE users ADD COLUMN age INTEGER; -- trailing inline comment
		-- Interleaved comment
		CREATE TABLE logs (msg TEXT);
		-- Final comment line
	`
	stmts, err := splitSQL(input)
	if err != nil {
		t.Fatalf("splitSQL() error = %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("len(stmts) = %d, want 2; got: %#v", len(stmts), stmts)
	}
	if stmts[0] != "ALTER TABLE users ADD COLUMN age INTEGER" {
		t.Errorf("stmts[0] = %q, want %q", stmts[0], "ALTER TABLE users ADD COLUMN age INTEGER")
	}
	if stmts[1] != "CREATE TABLE logs (msg TEXT)" {
		t.Errorf("stmts[1] = %q, want %q", stmts[1], "CREATE TABLE logs (msg TEXT)")
	}
}

func TestMigration17_Splitter_SemicolonInStringLiteral(t *testing.T) {
	t.Parallel()
	input := `
		INSERT INTO messages (text) VALUES ('hello; world; this is a test;');
		UPDATE messages SET text = 'it''s a quote; with a semicolon;' WHERE id = 1;
	`
	stmts, err := splitSQL(input)
	if err != nil {
		t.Fatalf("splitSQL() error = %v", err)
	}
	if len(stmts) != 2 {
		t.Fatalf("len(stmts) = %d, want 2", len(stmts))
	}
	if stmts[0] != "INSERT INTO messages (text) VALUES ('hello; world; this is a test;')" {
		t.Errorf("stmts[0] = %q", stmts[0])
	}
	if stmts[1] != "UPDATE messages SET text = 'it''s a quote; with a semicolon;' WHERE id = 1" {
		t.Errorf("stmts[1] = %q", stmts[1])
	}
}

func TestMigration17_Splitter_NoTrailingSemicolon(t *testing.T) {
	t.Parallel()
	input := `CREATE TABLE no_semi (id INTEGER)`
	stmts, err := splitSQL(input)
	if err != nil {
		t.Fatalf("splitSQL() error = %v", err)
	}
	if len(stmts) != 1 {
		t.Fatalf("len(stmts) = %d, want 1", len(stmts))
	}
	if stmts[0] != "CREATE TABLE no_semi (id INTEGER)" {
		t.Errorf("stmts[0] = %q", stmts[0])
	}
}

func TestMigration17_Splitter_RoundTrip(t *testing.T) {
	t.Parallel()
	for _, file := range schema17Files {
		t.Run(file, func(t *testing.T) {
			data, err := schema17FS.ReadFile(file)
			if err != nil {
				t.Fatalf("ReadFile(%s): %v", file, err)
			}
			stmts, err := splitSQL(string(data))
			if err != nil {
				t.Fatalf("splitSQL(%s): %v", file, err)
			}
			if len(stmts) == 0 {
				t.Fatalf("%s yielded 0 statements", file)
			}
			for i, stmt := range stmts {
				if !hasAllowedPrefix(stmt) {
					t.Errorf("%s statement %d does not start with an allowed prefix: %q", file, i, stmt)
				}
			}
		})
	}
}

func TestMigration17_Splitter_Errors(t *testing.T) {
	t.Parallel()
	unclosedString := `SELECT 'unclosed string;`
	if _, err := splitSQL(unclosedString); err == nil {
		t.Errorf("splitSQL(%q) expected error, got nil", unclosedString)
	}

	unclosedTrigger := `CREATE TRIGGER t AFTER INSERT ON x BEGIN SELECT 1;`
	if _, err := splitSQL(unclosedTrigger); err == nil {
		t.Errorf("splitSQL(%q) expected error, got nil", unclosedTrigger)
	}

	unclosedComment := `/* unclosed comment`
	if _, err := splitSQL(unclosedComment); err == nil {
		t.Errorf("splitSQL(%q) expected error, got nil", unclosedComment)
	}
}

func TestMigration17_HashPin(t *testing.T) {
	t.Parallel()
	expectedHashes := map[string]string{
		"schema17/01_columns.sql":     "f3b77702db076aa5a93c6ce8e6203beac4cdc04e47fe48dacff5462fe65498f0",
		"schema17/02_r5_issuance.sql": "01443c1e6b7f20c947c8be0ea7bd29485e7f89f597389594f178e00665eb78cf",
		"schema17/03_r5_a1.sql":       "c6a5551336194a6e186132c8ff5affe4dece8a5e351690070c5c3b231fa5bd07",
		"schema17/04_r5_a2.sql":       "f4974481e398cf1ee0ddbce6018d67ee43c4157a445dde30f725b5ab900b0419",
	}

	for file, wantHash := range expectedHashes {
		t.Run(file, func(t *testing.T) {
			data, err := schema17FS.ReadFile(file)
			if err != nil {
				t.Fatalf("ReadFile(%s): %v", file, err)
			}
			sum := sha256.Sum256(data)
			gotHash := hex.EncodeToString(sum[:])
			if gotHash != wantHash {
				t.Fatalf("%s hash = %s, want %s", file, gotHash, wantHash)
			}
		})
	}
}
