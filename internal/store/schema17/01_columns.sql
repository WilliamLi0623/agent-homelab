-- sessions and epochs: versions and foreign-writer detection (R3-ABA, R3-3)
ALTER TABLE sessions       ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_epochs ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions       ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_epochs ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
-- epoch thread start
ALTER TABLE session_epochs ADD COLUMN thread_start_generation TEXT;            -- binding generation at E1
ALTER TABLE session_epochs ADD COLUMN thread_start_binding_revision INTEGER;   -- binding revision at E1
ALTER TABLE session_epochs ADD COLUMN thread_start_stray_thread_id TEXT;       -- E3s; never cleared by automation
CREATE TABLE session_schema_guard (id INTEGER PRIMARY KEY CHECK (id = 1), min_writer_schema INTEGER NOT NULL);
INSERT INTO session_schema_guard VALUES (1, 17);
CREATE UNIQUE INDEX session_epochs_one_nonterminal_per_session
  ON session_epochs(session_id) WHERE state NOT IN ('FAILED', 'STOPPED');
-- bindings and replacement rows: the literal set below
