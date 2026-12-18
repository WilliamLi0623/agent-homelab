package store

const migration27Version = 27

// Migration 27 records an operator-confirmed GitHub pull request URL alongside
// the attempt's remote_state so read-only views can surface publication state.
var migration27Statements = []string{
	"ALTER TABLE git_refs ADD COLUMN pull_request_url TEXT NOT NULL DEFAULT ''",
}
