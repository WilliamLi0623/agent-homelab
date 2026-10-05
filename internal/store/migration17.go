package store

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed schema17/*.sql
var schema17FS embed.FS

// schema17Files lists the SQL files defining schema version 17 in required application order.
var schema17Files = []string{
	"schema17/01_columns.sql",
	"schema17/02_r5_issuance.sql",
	"schema17/03_r5_a1.sql",
	"schema17/04_r5_a2.sql",
}

// allowedStatementPrefixes contains the valid leading keywords for schema-17 statements.
var allowedStatementPrefixes = []string{"ALTER", "CREATE", "INSERT", "DROP", "UPDATE", "DELETE"}

var migration17StatementsCache = loadMigration17Statements()

// migration17Statements returns the parsed schema-17 statements. Registration in schemaMigrations
// is deferred to a later WP-01B task once existing store callers adopt the schema-17 discipline.
func migration17Statements() []string {
	if len(migration17StatementsCache) == 0 {
		panic("migration17: empty statement cache")
	}
	return migration17StatementsCache
}

// loadMigration17Statements loads, splits, and validates the embedded schema-17 SQL files.
// It fails loudly (panics) if any file cannot be read, split, or contains invalid statements.
func loadMigration17Statements() []string {
	var allStmts []string
	for _, file := range schema17Files {
		data, err := schema17FS.ReadFile(file)
		if err != nil {
			panic(fmt.Sprintf("migration17: read %s: %v", file, err))
		}
		stmts, err := splitSQL(string(data))
		if err != nil {
			panic(fmt.Sprintf("migration17: split %s: %v", file, err))
		}
		if len(stmts) == 0 {
			panic(fmt.Sprintf("migration17: %s yielded no statements", file))
		}
		for _, stmt := range stmts {
			if !hasAllowedPrefix(stmt) {
				panic(fmt.Sprintf("migration17: statement in %s starts with unexpected keyword: %q", file, stmt))
			}
		}
		allStmts = append(allStmts, stmts...)
	}
	return allStmts
}

func hasAllowedPrefix(stmt string) bool {
	upper := strings.ToUpper(stmt)
	for _, prefix := range allowedStatementPrefixes {
		if strings.HasPrefix(upper, prefix) {
			if len(stmt) == len(prefix) || isWhitespace(stmt[len(prefix)]) {
				return true
			}
		}
	}
	return false
}

func isWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

func isIdent(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

func matchWord(s string, i int, word string) bool {
	if i+len(word) > len(s) {
		return false
	}
	if i > 0 && isIdent(s[i-1]) {
		return false
	}
	if !strings.EqualFold(s[i:i+len(word)], word) {
		return false
	}
	if i+len(word) < len(s) && isIdent(s[i+len(word)]) {
		return false
	}
	return true
}

// splitSQL splits sqlText into individual SQL statements.
// A statement ends at ';' outside of string literals, comments, and the BEGIN...END
// body of a trigger. Empty statements and '-- ' comments are stripped.
func splitSQL(sqlText string) ([]string, error) {
	var statements []string
	var buf strings.Builder
	inString := false
	depth := 0
	n := len(sqlText)
	i := 0

	for i < n {
		c := sqlText[i]

		if inString {
			if c == '\'' {
				if i+1 < n && sqlText[i+1] == '\'' {
					buf.WriteString("''")
					i += 2
					continue
				}
				inString = false
				buf.WriteByte('\'')
				i++
				continue
			}
			buf.WriteByte(c)
			i++
			continue
		}

		// Line comments: --
		if c == '-' && i+1 < n && sqlText[i+1] == '-' {
			for i < n && sqlText[i] != '\n' {
				i++
			}
			if i < n && sqlText[i] == '\n' {
				if buf.Len() > 0 {
					buf.WriteByte('\n')
				}
				i++
			}
			continue
		}

		// Block comments: /* ... */
		if c == '/' && i+1 < n && sqlText[i+1] == '*' {
			i += 2
			for i+1 < n && !(sqlText[i] == '*' && sqlText[i+1] == '/') {
				i++
			}
			if i+1 >= n {
				return nil, fmt.Errorf("unclosed block comment at end of SQL")
			}
			i += 2
			if buf.Len() > 0 {
				buf.WriteByte(' ')
			}
			continue
		}

		// Single quote enters string literal
		if c == '\'' {
			inString = true
			buf.WriteByte('\'')
			i++
			continue
		}

		// Semicolon outside string and trigger body
		if c == ';' && depth == 0 {
			stmt := strings.TrimSpace(buf.String())
			if stmt != "" {
				statements = append(statements, stmt)
			}
			buf.Reset()
			i++
			continue
		}

		// Keyword tracking for BEGIN ... END blocks in triggers
		if matchWord(sqlText, i, "BEGIN") {
			depth++
		} else if depth > 0 && matchWord(sqlText, i, "CASE") {
			depth++
		} else if depth > 0 && matchWord(sqlText, i, "END") {
			depth--
		}

		buf.WriteByte(c)
		i++
	}

	if inString {
		return nil, fmt.Errorf("unclosed string literal at end of SQL")
	}
	if depth != 0 {
		return nil, fmt.Errorf("unbalanced BEGIN/END blocks (depth %d) at end of SQL", depth)
	}

	stmt := strings.TrimSpace(buf.String())
	if stmt != "" {
		statements = append(statements, stmt)
	}
	return statements, nil
}
