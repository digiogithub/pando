package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/db"
	"github.com/pressly/goose/v3"
)

func openDB(t *testing.T, upTo int64) *sql.DB {
	t.Helper()
	conn, err := sql.Open(db.DriverName, filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	goose.SetBaseFS(db.FS)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if upTo > 0 {
		err = goose.UpTo(conn, "migrations", upTo)
	} else {
		err = goose.Up(conn, "migrations")
	}
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func parts(items ...[2]any) string {
	var out []map[string]any
	for _, it := range items {
		out = append(out, map[string]any{"type": it[0], "data": it[1]})
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func textParts(s string) string {
	return parts([2]any{"text", map[string]string{"text": s}})
}

func newSession(t *testing.T, conn *sql.DB, id string) {
	t.Helper()
	if _, err := conn.Exec(`INSERT INTO sessions (id, title, created_at, updated_at) VALUES (?, 't', 1, 1)`, id); err != nil {
		t.Fatal(err)
	}
}

func addMsg(t *testing.T, conn *sql.DB, session, id, role, partsJSON string, created int64) {
	t.Helper()
	if _, err := conn.Exec(`INSERT INTO messages (id, session_id, role, parts, created_at, updated_at) VALUES (?,?,?,?,?,?)`,
		id, session, role, partsJSON, created, created); err != nil {
		t.Fatal(err)
	}
}

func ids(hits []Hit) string {
	var s []string
	for _, h := range hits {
		s = append(s, h.MessageID)
	}
	return strings.Join(s, ",")
}

func TestMigrationFreshAndExisting(t *testing.T) {
	// Existing DB: messages written before the migration are backfilled lazily.
	conn := openDB(t, 20261208000001)
	newSession(t, conn, "s1")
	addMsg(t, conn, "s1", "m1", "user", textParts("fix the zebra crossing bug"), 10)
	if err := goose.Up(conn, "migrations"); err != nil {
		t.Fatal(err)
	}
	s := NewSQLiteSearcher(conn)
	hits, err := s.Search(context.Background(), "s1", "zebra", SearchOptions{})
	if err != nil || ids(hits) != "m1" {
		t.Fatalf("backfill hits=%v err=%v", hits, err)
	}
	// Fresh DB applies cleanly too and down migration works.
	fresh := openDB(t, 0)
	if _, err := fresh.Exec(`SELECT count(*) FROM message_search`); err != nil {
		t.Fatal(err)
	}
	if err := goose.Down(fresh, "migrations"); err != nil {
		t.Fatal(err)
	}
}

func TestIndexMaintenanceCreateUpdateDelete(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	s := NewSQLiteSearcher(conn)

	addMsg(t, conn, "s1", "m1", "user", textParts("alpha migration plan"), 10)
	if hits, _ := s.Search(ctx, "s1", "alpha", SearchOptions{}); ids(hits) != "m1" {
		t.Fatalf("created message not searchable: %v", hits)
	}
	// Update (the updated_at trigger bumps the timestamp).
	if _, err := conn.Exec(`UPDATE messages SET parts = ? WHERE id = 'm1'`, textParts("beta rollout plan")); err != nil {
		t.Fatal(err)
	}
	if hits, _ := s.Search(ctx, "s1", "alpha", SearchOptions{}); len(hits) != 0 {
		t.Fatalf("stale text still indexed: %v", hits)
	}
	if hits, _ := s.Search(ctx, "s1", "beta", SearchOptions{}); ids(hits) != "m1" {
		t.Fatalf("updated text not indexed: %v", hits)
	}
	if _, err := conn.Exec(`DELETE FROM messages WHERE id = 'm1'`); err != nil {
		t.Fatal(err)
	}
	if hits, _ := s.Search(ctx, "s1", "beta", SearchOptions{}); len(hits) != 0 {
		t.Fatalf("deleted message still searchable: %v", hits)
	}
	// Session cascade also clears the index.
	addMsg(t, conn, "s1", "m2", "user", textParts("gamma"), 11)
	s.Search(ctx, "s1", "gamma", SearchOptions{})
	if _, err := conn.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`DELETE FROM sessions WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	conn.QueryRow(`SELECT count(*) FROM message_search_docs`).Scan(&n)
	if n != 0 {
		t.Fatalf("docs left after session delete: %d", n)
	}
}

func TestSearchRankingRolesBoundaryAndPrefix(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	newSession(t, conn, "other")
	s := NewSQLiteSearcher(conn)

	addMsg(t, conn, "s1", "old-user", "user", textParts("please investigate the kubernetes ingress timeout"), 10)
	addMsg(t, conn, "s1", "old-asst", "assistant", textParts("ingress ingress ingress timeout found in nginx config"), 11)
	addMsg(t, conn, "s1", "old-tool", "tool", parts([2]any{"tool_result", map[string]any{"name": "bash", "content": "error: ingress controller crashloop"}}), 12)
	addMsg(t, conn, "s1", "asst-call", "assistant", parts(
		[2]any{"tool_call", map[string]any{"name": "grep", "input": `{"pattern":"crashloop"}`}}), 13)
	addMsg(t, conn, "s1", "summary", "assistant", textParts("summary of earlier work"), 20)
	addMsg(t, conn, "s1", "new", "user", textParts("now check the ingress again"), 21)
	addMsg(t, conn, "other", "foreign", "user", textParts("ingress secret from another session"), 10)
	if _, err := conn.Exec(`UPDATE sessions SET summary_message_id = 'summary' WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}

	hits, err := s.Search(ctx, "s1", "ingress", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if ids(hits) != "old-asst,old-user,new" && ids(hits) != "old-asst,new,old-user" {
		t.Fatalf("ranking/roles: %s", ids(hits))
	}
	if hits[0].MessageID != "old-asst" || !hits[0].BeforeBoundary || hits[0].Snippet == "" || hits[0].Score <= 0 {
		t.Fatalf("top hit: %+v", hits[0])
	}
	for _, h := range hits {
		if h.MessageID == "foreign" || h.MessageID == "old-tool" {
			t.Fatalf("leaked %s", h.MessageID)
		}
		if h.MessageID == "new" && h.BeforeBoundary {
			t.Fatal("new message flagged as compacted")
		}
	}
	// Tool role + tool call text only with roles including tool.
	hits, _ = s.Search(ctx, "s1", "crashloop", SearchOptions{})
	if len(hits) != 0 {
		t.Fatalf("tool content found without tool role: %v", hits)
	}
	hits, _ = s.Search(ctx, "s1", "crashloop", SearchOptions{Roles: []string{"user", "assistant", "tool"}})
	if ids(hits) != "old-tool,asst-call" && ids(hits) != "asst-call,old-tool" {
		t.Fatalf("tool search: %s", ids(hits))
	}
	// Boundary-only and limit.
	hits, _ = s.Search(ctx, "s1", "ingress", SearchOptions{BeforeBoundaryOnly: true})
	for _, h := range hits {
		if !h.BeforeBoundary {
			t.Fatalf("BeforeBoundaryOnly returned %s", h.MessageID)
		}
	}
	if len(hits) != 2 {
		t.Fatalf("before-boundary hits=%d", len(hits))
	}
	if hits, _ = s.Search(ctx, "s1", "ingress", SearchOptions{Limit: 1}); len(hits) != 1 {
		t.Fatalf("limit: %d", len(hits))
	}
	// Prefix match and OR fallback when the phrase / AND find nothing.
	if hits, _ = s.Search(ctx, "s1", "kuber", SearchOptions{}); ids(hits) != "old-user" {
		t.Fatalf("prefix: %v", hits)
	}
	if hits, _ = s.Search(ctx, "s1", "nginx unicorn", SearchOptions{}); ids(hits) != "old-asst" {
		t.Fatalf("or fallback: %v", hits)
	}
	// FTS operators and punctuation in the query are inert.
	if _, err = s.Search(ctx, "s1", `ingress AND "OR NOT ( * `+"`", SearchOptions{}); err != nil {
		t.Fatalf("operator query: %v", err)
	}
	if _, err = s.Search(ctx, "s1", "?!", SearchOptions{}); err == nil {
		t.Fatal("expected error for query without words")
	}
}

func TestReadWindow(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	newSession(t, conn, "other")
	s := NewSQLiteSearcher(conn)
	for i := 1; i <= 10; i++ {
		// Several messages share a second: rowid order must hold.
		addMsg(t, conn, "s1", fmt.Sprintf("m%02d", i), "user", textParts(fmt.Sprintf("message number %d", i)), int64(100+i/3))
	}
	addMsg(t, conn, "other", "foreign", "user", textParts("nope"), 100)

	get := func(dir string, limit int) string {
		ex, err := s.Read(ctx, "s1", "m05", ReadOptions{Direction: dir, Limit: limit})
		if err != nil {
			t.Fatal(err)
		}
		var o []string
		for _, e := range ex {
			o = append(o, e.MessageID)
		}
		return strings.Join(o, ",")
	}
	if g := get("around", 5); g != "m03,m04,m05,m06,m07" {
		t.Fatalf("around: %s", g)
	}
	if g := get("before", 3); g != "m03,m04,m05" {
		t.Fatalf("before: %s", g)
	}
	if g := get("after", 3); g != "m05,m06,m07" {
		t.Fatalf("after: %s", g)
	}
	if g := get("", 0); g != "m02,m03,m04,m05,m06,m07,m08" {
		t.Fatalf("default: %s", g)
	}
	if _, err := s.Read(ctx, "s1", "foreign", ReadOptions{}); err == nil {
		t.Fatal("read crossed sessions")
	}
	if _, err := s.Read(ctx, "s1", "m05", ReadOptions{Direction: "sideways"}); err == nil {
		t.Fatal("bad direction accepted")
	}

	// Rendering and caps.
	big := strings.Repeat("x", 5000)
	addMsg(t, conn, "s1", "big", "assistant", parts(
		[2]any{"text", map[string]string{"text": "see tool"}},
		[2]any{"tool_call", map[string]any{"name": "bash", "input": `{"cmd":"ls"}`}},
		[2]any{"tool_result", map[string]any{"name": "bash", "content": big}},
	), 200)
	ex, _ := s.Read(ctx, "s1", "big", ReadOptions{Direction: "after"})
	if len(ex) != 1 || !ex[0].Truncated || !strings.Contains(ex[0].Text, "[tool call] bash") || len([]rune(ex[0].Text)) != DefaultExcerptCap {
		t.Fatalf("excerpt: truncated=%v len=%d", ex[0].Truncated, len(ex[0].Text))
	}
	ex, _ = s.Read(ctx, "s1", "big", ReadOptions{Direction: "after", Full: true})
	if ex[0].Truncated || len(ex[0].Text) < 5000 {
		t.Fatalf("full excerpt truncated=%v len=%d", ex[0].Truncated, len(ex[0].Text))
	}
}

func TestSplitTailMarkerStrict(t *testing.T) {
	m := TailMarker("m-42")
	if id, rest := SplitTailMarker("body\n\n---\ncontinues\n" + m + "\n"); id != "m-42" || rest != "body\n\n---\ncontinues" {
		t.Fatalf("id=%q rest=%q", id, rest)
	}
	for _, text := range []string{
		"user quotes " + m + " and goes on",    // mid-text
		m + "\nmore text after",                // not the last line
		"prefix " + m,                          // not alone on its line
		TailMarkerOpen + " " + TailMarkerClose, // empty id
		"<!-- pando:tail=m-42 -->",             // old unnonced marker
	} {
		if id, rest := SplitTailMarker(text); id != "" || rest != text {
			t.Fatalf("accepted %q -> %q", text, id)
		}
	}
}

func TestSearchSkipsCheckpointsAndNotices(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	s := NewSQLiteSearcher(conn)
	addMsg(t, conn, "s1", "real", "user", textParts("the zebra deploy failed"), 10)
	addMsg(t, conn, "s1", "cp", "assistant", textParts("Context checkpoint. zebra zebra zebra\n"+TailMarker("real")), 11)
	addMsg(t, conn, "s1", "note", "user", textParts("<system-update>\nzebra zebra mode changed\n</system-update>"), 12)
	// A user quoting the marker is still a real message.
	addMsg(t, conn, "s1", "quote", "user", textParts("what is "+TailMarker("real")+" zebra?"), 13)
	hits, err := s.Search(ctx, "s1", "zebra", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := ids(hits)
	if got != "real,quote" && got != "quote,real" {
		t.Fatalf("hits=%s", got)
	}
}

func TestBoundaryUsesTailStart(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	s := NewSQLiteSearcher(conn)
	addMsg(t, conn, "s1", "a", "user", textParts("alpha ingress"), 10)
	addMsg(t, conn, "s1", "b", "user", textParts("beta ingress"), 11)
	addMsg(t, conn, "s1", "c", "assistant", textParts("gamma ingress"), 11) // same second as the tail start
	addMsg(t, conn, "s1", "cp", "assistant", textParts("Context checkpoint.\n"+TailMarker("b")), 12)
	if _, err := conn.Exec(`UPDATE sessions SET summary_message_id = 'cp' WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	hits, err := s.Search(ctx, "s1", "ingress", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]bool{}
	for _, h := range hits {
		before[h.MessageID] = h.BeforeBoundary
	}
	if !before["a"] || before["b"] || before["c"] || len(before) != 3 {
		t.Fatalf("BeforeBoundary=%v", before)
	}
	// A missing tail message falls back to the checkpoint itself.
	if _, err := conn.Exec(`UPDATE messages SET parts = ? WHERE id = 'cp'`, textParts("Context checkpoint.\n"+TailMarker("gone"))); err != nil {
		t.Fatal(err)
	}
	hits, _ = s.Search(ctx, "s1", "ingress", SearchOptions{})
	for _, h := range hits {
		if !h.BeforeBoundary {
			t.Fatalf("%s should be before the checkpoint", h.MessageID)
		}
	}
}

func TestSyncReadOnlyWhenUnchangedAndStateCleanup(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	s := NewSQLiteSearcher(conn)
	addMsg(t, conn, "s1", "m1", "user", textParts("hello zebra"), 10)
	if err := s.Sync(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	// Any further write to the index would now fail: an unchanged session must
	// be synced read-only.
	for _, trg := range []string{
		`CREATE TRIGGER no_state_write BEFORE UPDATE ON message_search_state BEGIN SELECT RAISE(ABORT, 'write'); END`,
		`CREATE TRIGGER no_state_insert BEFORE INSERT ON message_search_state BEGIN SELECT RAISE(ABORT, 'write'); END`,
		`CREATE TRIGGER no_docs_write BEFORE UPDATE ON message_search_docs BEGIN SELECT RAISE(ABORT, 'write'); END`,
	} {
		if _, err := conn.Exec(trg); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 3; i++ {
		if err := s.Sync(ctx, "s1"); err != nil {
			t.Fatalf("sync wrote although nothing changed: %v", err)
		}
	}
	for _, name := range []string{"no_state_write", "no_state_insert", "no_docs_write"} {
		if _, err := conn.Exec(`DROP TRIGGER ` + name); err != nil {
			t.Fatal(err)
		}
	}
	// Deleting the session removes its index state.
	if _, err := conn.Exec(`DELETE FROM sessions WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := conn.QueryRow(`SELECT count(*) FROM message_search_state`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("state rows=%d err=%v", n, err)
	}
}

func TestListMessagesBySessionOrdersSameSecondByRowid(t *testing.T) {
	conn := openDB(t, 0)
	newSession(t, conn, "s1")
	// Inserted out of id order, all within the same second.
	for _, id := range []string{"z", "a", "m"} {
		addMsg(t, conn, "s1", id, "user", textParts(id), 50)
	}
	addMsg(t, conn, "s1", "early", "user", textParts("e"), 49)
	got, err := db.New(conn).ListMessagesBySession(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, m := range got {
		order = append(order, m.ID)
	}
	if strings.Join(order, ",") != "early,z,a,m" {
		t.Fatalf("order=%v", order)
	}
}
