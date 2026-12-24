package history

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func newChild(t *testing.T, conn *sql.DB, id, parent, title string, created int64) {
	t.Helper()
	if _, err := conn.Exec(`INSERT INTO sessions (id, parent_session_id, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		id, parent, title, created, created); err != nil {
		t.Fatal(err)
	}
}

func refIDs(refs []SessionRef) string {
	var s []string
	for _, r := range refs {
		s = append(s, r.ID)
	}
	return strings.Join(s, ",")
}

func TestScopeSubagentTranscripts(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	s := NewSQLiteSearcher(conn)

	newSession(t, conn, "root")
	newChild(t, conn, "task-1", "root", "Explore the lexer", 2)
	newChild(t, conn, "title-root", "root", "Generate a title", 3)
	newChild(t, conn, "task-1a", "task-1", "Nested helper", 4)
	newChild(t, conn, "d2", "task-1a", "depth 3", 5)
	newChild(t, conn, "d3", "d2", "depth 4", 6)
	newSession(t, conn, "other")

	addMsg(t, conn, "root", "r1", "user", textParts("please delegate the lexer survey"), 10)
	addMsg(t, conn, "task-1", "c1", "assistant", textParts("the tokenizer lives in scanner_zebra.go"), 11)
	addMsg(t, conn, "task-1a", "c2", "assistant", textParts("nested found zebra helper too"), 12)
	addMsg(t, conn, "other", "o1", "assistant", textParts("unrelated zebra note"), 13)

	refs, err := ResolveScope(ctx, s, "root", ScopeSubagents)
	if err != nil {
		t.Fatal(err)
	}
	if got := refIDs(refs); got != "task-1,task-1a,d2" {
		t.Fatalf("descendants = %s (title session skipped, depth <= 3)", got)
	}
	if refs[0].Title != "Explore the lexer" || refs[0].Depth != 1 || refs[1].Depth != 2 || refs[1].ParentID != "task-1" {
		t.Fatalf("refs = %+v", refs)
	}

	// Default scope: the subagent's message is out of reach.
	hits, _, err := SearchAutoWidenRanked(ctx, s, "root", "zebra", SearchOptions{})
	if err != nil || len(hits) != 0 {
		t.Fatalf("session scope must not see children: %v %v", ids(hits), err)
	}

	all, err := ResolveScope(ctx, s, "root", ScopeAll)
	if err != nil || refIDs(all) != "root,task-1,task-1a,d2" {
		t.Fatalf("all = %s %v", refIDs(all), err)
	}
	sh, info, err := SearchScoped(ctx, s, all, "zebra", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range sh {
		got = append(got, h.MessageID+"@"+h.Session.ID)
	}
	// Both are each session's best hit; the higher bm25 goes first.
	if j := strings.Join(got, ","); (j != "c1@task-1,c2@task-1a" && j != "c2@task-1a,c1@task-1") || info.Ranking != RankingLexical {
		t.Fatalf("scoped hits = %v info=%+v", got, info)
	}

	// Read locates the owning session inside the scope only.
	ref, err := LocateMessage(ctx, s, all, "c2")
	if err != nil || ref.ID != "task-1a" {
		t.Fatalf("locate c2 = %+v %v", ref, err)
	}
	if _, err := LocateMessage(ctx, s, all, "o1"); err == nil {
		t.Fatal("message of an unrelated session must not be located")
	}
	if _, err := LocateMessage(ctx, s, all, "missing"); err == nil {
		t.Fatal("missing message must error")
	}

	// No subagents yet.
	if refs, err := ResolveScope(ctx, s, "other", ScopeSubagents); err != nil || len(refs) != 0 {
		t.Fatalf("other: %v %v", refs, err)
	}
	if _, err := ResolveScope(ctx, s, "root", "everything"); err == nil {
		t.Fatal("invalid scope must error")
	}
}

func TestDescendantsCap(t *testing.T) {
	conn := openDB(t, 0)
	s := NewSQLiteSearcher(conn)
	newSession(t, conn, "root")
	for i, id := range []string{"a", "b", "c"} {
		newChild(t, conn, id, "root", id, int64(10+i))
	}
	refs, err := s.Descendants(context.Background(), "root", 3, 2)
	if err != nil || refIDs(refs) != "b,c" {
		t.Fatalf("cap keeps the newest, oldest first: %s %v", refIDs(refs), err)
	}
}
