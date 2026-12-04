package store

import (
	"fmt"
	"strings"
)

// migration25Version is the only place that names this migration's number, so
// an integration that renumbers it changes one constant.
const migration25Version = 25

// Migration 25 installs the hardened execution-maintenance guards on a database
// that recorded migration 23 before commit 52a2847 edited that migration in
// place. Store.migrate skips a recorded version, so such a database (the
// deployed Controller's) kept the pre-hardening shape:
//
//   - execution_maintenance_identity without the NEW.rowid IS NOT OLD.rowid
//     clause, so UPDATE OR REPLACE could move a receipt's rowid onto another
//     receipt and silently delete it without the DELETE guard firing;
//   - no execution_maintenance_binding, so an established worker binding could
//     be rewritten after a stop request or proof, or to a foreign identity.
//
// Both triggers are dropped and recreated from the exact text of the current
// migration 23, so the result is byte-identical to a fresh database. On a
// database that already ran the hardened migration 23 this replaces each
// trigger with the same definition. The old identity guard is a strict subset
// of the new one, so nothing is weakened; no row is read or written, and the
// drop and create commit in the one migration transaction.
var migration25Statements = []string{
	"DROP TRIGGER IF EXISTS execution_maintenance_identity",
	migration23Statement("CREATE TRIGGER execution_maintenance_identity "),
	"DROP TRIGGER IF EXISTS execution_maintenance_binding",
	migration23Statement("CREATE TRIGGER execution_maintenance_binding "),
}

// migration23Statement returns the one migration-23 statement with prefix.
func migration23Statement(prefix string) string {
	found := ""
	for _, statement := range migration23Statements {
		if strings.HasPrefix(statement, prefix) {
			if found != "" {
				panic(fmt.Sprintf("migration25: duplicate migration 23 statement %q", prefix))
			}
			found = statement
		}
	}
	if found == "" {
		panic(fmt.Sprintf("migration25: migration 23 statement %q is missing", prefix))
	}
	return found
}
