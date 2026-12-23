package tools

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/db"
)

func openToolOutputDB(t *testing.T) *sql.DB {
	t.Helper()
	conn, err := db.Open(filepath.Join(t.TempDir(), "pando.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(conn) })
	return conn
}

// installToolOutputStore installs a store over a fresh DB for the test and
// restores the previous store afterwards.
func installToolOutputStore(t *testing.T, conn *sql.DB, sessionCap, globalCap int64) *SQLToolOutputStore {
	t.Helper()
	prev := currentToolOutputStore()
	st := NewSQLToolOutputStore(conn).WithCaps(sessionCap, globalCap)
	SetToolOutputStore(st)
	t.Cleanup(func() { SetToolOutputStore(prev) })
	return st
}

func bigToolOutput(tag string, lines int) string {
	var sb strings.Builder
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&sb, "%s line %04d: lorem ipsum dolor sit amet consectetur\n", tag, i)
	}
	return sb.String()
}

func incompressible(n int) string {
	r := rand.New(rand.NewSource(1))
	b := make([]byte, n)
	r.Read(b)
	return string(b)
}

func interceptedCacheID(t *testing.T, resp ToolResponse) string {
	t.Helper()
	const marker = `cache_id: "`
	i := strings.Index(resp.Content, marker)
	if i < 0 {
		t.Fatalf("response was not cached: %.200s", resp.Content)
	}
	rest := resp.Content[i+len(marker):]
	return rest[:strings.IndexByte(rest, '"')]
}

func TestCacheStorePersistsAndReloadsAfterRestart(t *testing.T) {
	conn := openToolOutputDB(t)
	installToolOutputStore(t, conn, ToolOutputSessionCapBytes, ToolOutputGlobalCapBytes)

	const session = "sess-durable"
	content := bigToolOutput("restart", 1200)
	cache := NewSessionCache(session)
	resp := InterceptToolResponse(cache, "call-1", "bash", NewTextResponse(content))
	id := interceptedCacheID(t, resp)

	// Simulated restart: a brand new, empty LRU for the same session.
	fresh := NewSessionCache(session)
	page, meta, err := fresh.GetPage(id, 1000, 5)
	if err != nil {
		t.Fatalf("GetPage after restart: %v", err)
	}
	if meta.TotalLines != strings.Count(content, "\n")+1 || meta.ToolName != "bash" {
		t.Fatalf("meta = %+v", meta)
	}
	if !strings.HasPrefix(page, "restart line 1000:") {
		t.Fatalf("page = %q", page)
	}
	if got, _ := fresh.Get(id); got == nil || got.Content != content {
		t.Fatal("reloaded content differs from the original output")
	}

	// Search also falls back to the store (eviction path: drop the LRU entry).
	fresh.Delete(id)
	found, _, err := fresh.SearchInCache(id, "line 0777", 0, 10)
	if err != nil || !strings.Contains(found, "line 0777") {
		t.Fatalf("SearchInCache = %q, %v", found, err)
	}

	// Another session cannot read the output by cache_id.
	if _, _, err := NewSessionCache("other").GetPage(id, 0, 1); err == nil {
		t.Fatal("cache entry leaked across sessions")
	}

	// Stored compressed.
	var codec string
	var raw, stored int64
	if err := conn.QueryRow(`SELECT codec, raw_bytes, stored_bytes FROM tool_output_store WHERE cache_id = ?`, id).Scan(&codec, &raw, &stored); err != nil {
		t.Fatal(err)
	}
	if codec != toolOutputCodecGzip || raw != int64(len(content)) || stored >= raw {
		t.Fatalf("codec=%s raw=%d stored=%d", codec, raw, stored)
	}
}

func TestCacheReadToolUsesStoreWithoutRegisteredCache(t *testing.T) {
	conn := openToolOutputDB(t)
	installToolOutputStore(t, conn, ToolOutputSessionCapBytes, ToolOutputGlobalCapBytes)

	const session = "sess-cache-read-restart"
	content := bigToolOutput("tool", 400)
	id := interceptedCacheID(t, InterceptToolResponse(NewSessionCache(session), "c", "grep", NewTextResponse(content)))
	UnregisterSessionCache(session)
	t.Cleanup(func() { UnregisterSessionCache(session) })

	ctx := context.WithValue(context.Background(), SessionIDContextKey, session)
	resp, err := NewCacheReadTool().Run(ctx, ToolCall{Input: fmt.Sprintf(`{"cache_id":%q,"offset":350,"limit":3}`, id)})
	if err != nil || resp.IsError {
		t.Fatalf("cache_read: %v %s", err, resp.Content)
	}
	if !strings.Contains(resp.Content, "tool line 0350") {
		t.Fatalf("cache_read content = %s", resp.Content)
	}
}

func TestCacheStoreSessionDeleteCleanup(t *testing.T) {
	conn := openToolOutputDB(t)
	st := installToolOutputStore(t, conn, ToolOutputSessionCapBytes, ToolOutputGlobalCapBytes)
	ctx := context.Background()

	if _, err := conn.Exec(`INSERT INTO sessions(id, title, updated_at, created_at) VALUES ('s-del', 't', 1, 1), ('s-keep', 't', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"s-del", "s-keep"} {
		if err := st.Save(ctx, ToolOutputRecord{CacheID: "id-" + s, SessionID: s, ToolName: "bash", Content: bigToolOutput(s, 50)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.New(conn).DeleteSession(ctx, "s-del"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.Load(ctx, "s-del", "id-s-del"); found {
		t.Fatal("output of a deleted session survived")
	}
	if _, found, _ := st.Load(ctx, "s-keep", "id-s-keep"); !found {
		t.Fatal("output of another session was deleted")
	}

	// Sessions that are not rows of sessions (sub-agents) are deleted explicitly.
	if err := st.Save(ctx, ToolOutputRecord{CacheID: "sub", SessionID: "mesnada-1", Content: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteSession(ctx, "mesnada-1"); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := st.Load(ctx, "mesnada-1", "sub"); found {
		t.Fatal("DeleteSession left rows")
	}
}

func TestCacheStoreCapsEvictOldestFirst(t *testing.T) {
	conn := openToolOutputDB(t)
	ctx := context.Background()
	// Raw (incompressible-sized below the gzip threshold) entries of 900 bytes.
	entry := strings.Repeat("y", 900)
	st := installToolOutputStore(t, conn, 2000, 5000)

	for i := 0; i < 4; i++ {
		if err := st.Save(ctx, ToolOutputRecord{CacheID: fmt.Sprintf("a%d", i), SessionID: "A", Content: entry}); err != nil {
			t.Fatal(err)
		}
	}
	// Session cap 2000 keeps the two newest.
	for i, want := range []bool{false, false, true, true} {
		if _, found, _ := st.Load(ctx, "A", fmt.Sprintf("a%d", i)); found != want {
			t.Fatalf("session cap: a%d found=%v want %v", i, found, want)
		}
	}

	// Global cap 5000: A holds 1800; B adds 2x900, C adds 2x900 -> 5400 > 5000,
	// so the oldest row overall (a2) goes.
	for _, s := range []string{"B", "C"} {
		for i := 0; i < 2; i++ {
			if err := st.Save(ctx, ToolOutputRecord{CacheID: fmt.Sprintf("%s%d", s, i), SessionID: s, Content: entry}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, found, _ := st.Load(ctx, "A", "a2"); found {
		t.Fatal("global cap did not evict the oldest row")
	}
	if _, found, _ := st.Load(ctx, "A", "a3"); !found {
		t.Fatal("global cap evicted more than needed")
	}
	rows, bytes, err := db.New(conn).ToolOutputUsage(ctx, "")
	if err != nil || rows != 5 || bytes > 5000 {
		t.Fatalf("usage rows=%d bytes=%d err=%v", rows, bytes, err)
	}

	// An output over the session cap is refused, not stored.
	if err := st.Save(ctx, ToolOutputRecord{CacheID: "huge", SessionID: "A", Content: strings.Repeat("z", 999)}); err != nil {
		t.Fatalf("999 bytes should fit: %v", err)
	}
	if err := st.Save(ctx, ToolOutputRecord{CacheID: "huge2", SessionID: "A", Content: incompressible(2500)}); err == nil {
		t.Fatal("output over the session cap was stored")
	}
}

// Redaction parity: tool results go into messages verbatim, so the durable copy
// must hold exactly the bytes the LRU (and cache_read) hold, secrets included,
// and must not hold anything the in-memory cache does not.
func TestCacheStoreRedactionParity(t *testing.T) {
	conn := openToolOutputDB(t)
	installToolOutputStore(t, conn, ToolOutputSessionCapBytes, ToolOutputGlobalCapBytes)

	content := bigToolOutput("env", 350) + "AWS_SECRET_ACCESS_KEY=abcd1234 token=ghp_000000000000000000000000000000000000\n"
	cache := NewSessionCache("sess-parity")
	id := interceptedCacheID(t, InterceptToolResponse(cache, "c", "bash", NewTextResponse(content)))
	mem, ok := cache.Get(id)
	if !ok {
		t.Fatal("not in LRU")
	}
	rec, found, err := currentToolOutputStore().Load(context.Background(), "sess-parity", id)
	if err != nil || !found {
		t.Fatalf("not in store: %v", err)
	}
	if rec.Content != mem.Content || rec.Content != content {
		t.Fatal("durable copy differs from the in-memory / message copy")
	}

	// Errors and bypassed tools are neither cached nor persisted.
	InterceptToolResponse(cache, "c2", "edit", NewTextResponse(content))
	InterceptToolResponse(cache, "c3", "bash", NewTextErrorResponse(content))
	rows, _, _ := db.New(conn).ToolOutputUsage(context.Background(), "sess-parity")
	if rows != 1 {
		t.Fatalf("rows = %d, want only the cached output", rows)
	}
}

func TestCacheStoreDisabledKeepsLRUBehaviour(t *testing.T) {
	prev := currentToolOutputStore()
	SetToolOutputStore(nil)
	t.Cleanup(func() { SetToolOutputStore(prev) })

	cache := NewSessionCache("sess-nostore")
	id := interceptedCacheID(t, InterceptToolResponse(cache, "c", "bash", NewTextResponse(bigToolOutput("x", 400))))
	if _, _, err := NewSessionCache("sess-nostore").GetPage(id, 0, 1); err == nil {
		t.Fatal("entry found without a store after restart")
	}
	if _, _, err := cache.GetPage(id, 0, 1); err != nil {
		t.Fatal(err)
	}
}
