package db

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

// TestMigrationsAddEventsSessionIndex upgrades a database that already holds
// session-index events to the migration adding idx_events_subject_session and
// checks the session lookup then uses the index.
func TestMigrationsAddEventsSessionIndex(t *testing.T) {
	const preMigrationVersion = 20261224000001 // 20261224000001_add_message_embeddings.sql

	conn, err := sql.Open(DriverName, filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer conn.Close()

	goose.SetBaseFS(FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatalf("dialect: %v", err)
	}
	if err := goose.UpTo(conn, "migrations", preMigrationVersion); err != nil {
		t.Fatalf("goose up to pre-migration: %v", err)
	}

	for i, meta := range []string{
		`{"session_id":"s1","chunk_index":0}`,
		`{"session_id":"s1","chunk_index":1}`,
		`{"session_id":"s2","chunk_index":0}`,
		`{}`,
	} {
		if _, err := conn.Exec(`INSERT INTO events (subject, content, metadata) VALUES ('session', ?, ?)`, "chunk "+string(rune('a'+i)), meta); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}

	if err := goose.Up(conn, "migrations"); err != nil {
		t.Fatalf("goose up: %v", err)
	}

	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_events_subject_session'`).Scan(&n); err != nil {
		t.Fatalf("query index: %v", err)
	}
	if n != 1 {
		t.Fatalf("idx_events_subject_session missing")
	}

	if err := conn.QueryRow(`SELECT COUNT(*) FROM events WHERE subject = ? AND json_extract(metadata, '$.session_id') = ?`, "session", "s1").Scan(&n); err != nil {
		t.Fatalf("session query: %v", err)
	}
	if n != 2 {
		t.Fatalf("s1 rows = %d, want 2", n)
	}

	rows, err := conn.Query(`EXPLAIN QUERY PLAN SELECT id FROM events WHERE subject = ? AND json_extract(metadata, '$.session_id') = ?`, "session", "s1")
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	var plan []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		plan = append(plan, detail)
	}
	rows.Close()
	if !strings.Contains(strings.Join(plan, "\n"), "idx_events_subject_session") {
		t.Fatalf("session query does not use the index: %v", plan)
	}

	// Down and up again must both work.
	if err := goose.DownTo(conn, "migrations", preMigrationVersion); err != nil {
		t.Fatalf("goose down: %v", err)
	}
	if err := goose.Up(conn, "migrations"); err != nil {
		t.Fatalf("goose up again: %v", err)
	}
}
