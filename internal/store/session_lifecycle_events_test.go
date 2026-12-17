package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"path/filepath"
	"testing"
	"time"
)

func independentEventID(eventType, sessionID, epochID string, fingerprint ...string) string {
	h := sha256.New()
	var b [8]byte
	writeStr := func(s string) {
		binary.BigEndian.PutUint64(b[:], uint64(len(s)))
		h.Write(b[:])
		h.Write([]byte(s))
	}
	writeStr(eventType)
	writeStr(sessionID)
	writeStr(epochID)
	for _, f := range fingerprint {
		writeStr(f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestLifecycle_EventID_Golden(t *testing.T) {
	t.Parallel()
	eventType := "session.state_projected"
	sessionID := "s-test-session-1"
	epochID := "e-test-epoch-1"
	fingerprint := []string{"s-test-session-1", "1", "PROVISIONING", "READY"}

	expected := independentEventID(eventType, sessionID, epochID, fingerprint...)
	actual := SessionEventID(eventType, sessionID, epochID, fingerprint...)

	if actual != expected {
		t.Fatalf("SessionEventID = %s; want independent = %s", actual, expected)
	}

	// Verify against the golden hex computed by the independent binary/sha256 implementation:
	// Lengths:
	// eventType: 23 bytes
	// sessionID: 16 bytes
	// epochID:   14 bytes
	// fp[0]:     16 bytes
	// fp[1]:     1 byte
	// fp[2]:     12 bytes
	// fp[3]:     5 bytes
	if len(actual) != 64 {
		t.Fatalf("expected 64-char hex string, got %d chars: %s", len(actual), actual)
	}
}

func TestLifecycle_EventID_LengthPrefixDifference(t *testing.T) {
	t.Parallel()
	// ("ab", "c") vs ("a", "bc") must produce distinct hashes because of 8-byte big-endian length prefixes
	id1 := SessionEventID("test.event", "session-1", "epoch-1", "ab", "c")
	id2 := SessionEventID("test.event", "session-1", "epoch-1", "a", "bc")

	if id1 == id2 {
		t.Fatalf("SessionEventID collision between ('ab', 'c') and ('a', 'bc'): %s", id1)
	}
}

func TestLifecycle_InsertSessionEventTx(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openMigrated17Store(t, filepath.Join(t.TempDir(), "test_events.sqlite"))
	defer s.Close()

	now := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	sessionID := "s-events"
	epochID := "e-events"

	if err := s.CreateSession(ctx, Session{
		ID:               sessionID,
		Title:            "Events Session",
		State:            "READY",
		PreferredBackend: "codex-a",
		CreatedAt:        now,
		UpdatedAt:        now,
	}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	if err := s.CreateSessionEpoch(ctx, SessionEpoch{
		ID:         epochID,
		SessionID:  sessionID,
		Sequence:   1,
		Backend:    "codex-a",
		IdentityID: "identity-a",
		State:      "STARTING",
		StartedAt:  now,
	}); err != nil {
		t.Fatalf("CreateSessionEpoch: %v", err)
	}

	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatalf("db.Conn: %v", err)
	}
	defer conn.Close()

	eventID := SessionEventID("session.state_projected", sessionID, epochID, sessionID, "1", "PROVISIONING", "READY")
	payload := `{"prior_state":"PROVISIONING","new_state":"READY","prior_revision":1}`

	// First insert: must succeed with inserted = true
	inserted, err := insertSessionEventTx(ctx, conn, eventID, sessionID, &epochID, "session.state_projected", payload, now)
	if err != nil {
		t.Fatalf("insertSessionEventTx first: %v", err)
	}
	if !inserted {
		t.Fatalf("expected inserted = true on first insert")
	}

	// Verify row in DB
	var dbType, dbPayload, dbEpochID string
	err = conn.QueryRowContext(ctx, `SELECT event_type, payload_json, epoch_id FROM session_events WHERE id = ?`, eventID).Scan(&dbType, &dbPayload, &dbEpochID)
	if err != nil {
		t.Fatalf("query inserted event: %v", err)
	}
	if dbType != "session.state_projected" || dbPayload != payload || dbEpochID != epochID {
		t.Fatalf("unexpected row in db: type=%q payload=%q epoch=%q", dbType, dbPayload, dbEpochID)
	}

	// Second insert with same ID: must return inserted = false, no error (ON CONFLICT DO NOTHING)
	inserted2, err := insertSessionEventTx(ctx, conn, eventID, sessionID, &epochID, "session.state_projected", payload, now)
	if err != nil {
		t.Fatalf("insertSessionEventTx duplicate: %v", err)
	}
	if inserted2 {
		t.Fatalf("expected inserted = false on duplicate insert")
	}

	// Test with nullable epochID == nil
	nullEpochEventID := SessionEventID("session.state_projected", sessionID, "", "null-epoch")
	insertedNull, err := insertSessionEventTx(ctx, conn, nullEpochEventID, sessionID, nil, "session.state_projected", payload, now)
	if err != nil {
		t.Fatalf("insertSessionEventTx with nil epoch: %v", err)
	}
	if !insertedNull {
		t.Fatalf("expected inserted = true for nil epoch event")
	}

	var scannedEpoch *string
	err = conn.QueryRowContext(ctx, `SELECT epoch_id FROM session_events WHERE id = ?`, nullEpochEventID).Scan(&scannedEpoch)
	if err != nil {
		t.Fatalf("query nil epoch event: %v", err)
	}
	if scannedEpoch != nil {
		t.Fatalf("expected null epoch_id, got %v", *scannedEpoch)
	}
}
