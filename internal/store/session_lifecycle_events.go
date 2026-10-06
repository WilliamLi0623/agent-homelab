package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"io"
	"time"
)

// SessionEventID computes a deterministic event ID: hex(sha256 of enc(...)),
// where enc writes each field (eventType, sessionID, epochID, then each fingerprint element)
// as an 8-byte BIG-ENDIAN length followed by its UTF-8 bytes.
func SessionEventID(eventType, sessionID, epochID string, fingerprint ...string) string {
	h := sha256.New()
	var lenBuf [8]byte
	writeField := func(s string) {
		binary.BigEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		if len(s) > 0 {
			_, _ = io.WriteString(h, s)
		}
	}
	writeField(eventType)
	writeField(sessionID)
	writeField(epochID)
	for _, f := range fingerprint {
		writeField(f)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// insertSessionEventTx inserts a session_event row using INSERT ... ON CONFLICT(id) DO NOTHING.
// inserted is true when a row was added.
func insertSessionEventTx(ctx context.Context, conn *sql.Conn, id, sessionID string, epochID *string, eventType string, payloadJSON string, now time.Time) (bool, error) {
	var epochVal any
	if epochID != nil {
		epochVal = *epochID
	}
	res, err := conn.ExecContext(ctx,
		`INSERT INTO session_events (id, session_id, epoch_id, event_type, payload_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO NOTHING`,
		id, sessionID, epochVal, eventType, payloadJSON, formatSessionTime(now),
	)
	if err != nil {
		return false, err
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows > 0, nil
}
