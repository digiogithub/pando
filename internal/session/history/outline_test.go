package history

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func toolCall(name, input string) [2]any {
	return [2]any{"tool_call", map[string]any{"name": name, "input": input}}
}

func toolResult(name, content string) [2]any {
	return [2]any{"tool_result", map[string]any{"name": name, "content": content}}
}

// seedTurns builds: 3 compacted turns, a summary, 2 active turns, plus a
// system-update notice that must not start a turn.
func seedTurns(t *testing.T) *SQLiteSearcher {
	t.Helper()
	conn := openDB(t, 0)
	newSession(t, conn, "s1")
	newSession(t, conn, "other")
	ts := int64(100)
	next := func() int64 { ts++; return ts }
	for i := 0; i < 3; i++ {
		addMsg(t, conn, "s1", fmt.Sprintf("u%d", i), "user", textParts(fmt.Sprintf("old request %d about the parser", i)), next())
		addMsg(t, conn, "s1", fmt.Sprintf("a%d", i), "assistant", parts([2]any{"text", map[string]string{"text": "looking"}}, toolCall("bash", `{"cmd":"go test"}`), toolCall("view", `{"path":"a.go"}`)), next())
		addMsg(t, conn, "s1", fmt.Sprintf("t%d", i), "tool", parts(toolResult("bash", "ok"), toolResult("view", "package a")), next())
		addMsg(t, conn, "s1", fmt.Sprintf("r%d", i), "assistant", textParts(fmt.Sprintf("done with step %d", i)), next())
	}
	addMsg(t, conn, "s1", "sum", "assistant", textParts("Summary of the parser work so far"), next())
	addMsg(t, conn, "s1", "u3", "user", textParts("now   fix\nthe lexer "+strings.Repeat("please ", 40)), next())
	addMsg(t, conn, "s1", "note", "user", textParts("<system-update>\nmode changed\n</system-update>"), next())
	addMsg(t, conn, "s1", "a3", "assistant", parts(toolCall("edit", `{}`), toolCall("edit", `{}`), toolCall("grep", `{}`)), next())
	addMsg(t, conn, "s1", "t3", "tool", parts(toolResult("edit", "ok"), toolResult("edit", "ok"), toolResult("grep", "lexer.go:1")), next())
	addMsg(t, conn, "s1", "u4", "user", textParts("thanks"), next())
	addMsg(t, conn, "other", "x", "user", textParts("foreign"), next())
	if _, err := conn.Exec(`UPDATE sessions SET summary_message_id = 'sum' WHERE id = 's1'`); err != nil {
		t.Fatal(err)
	}
	return NewSQLiteSearcher(conn)
}

func turnIDs(o Outline) string {
	var s []string
	for _, t := range o.Turns {
		s = append(s, t.MessageID)
	}
	return strings.Join(s, ",")
}

func TestOutlineTurnsPagingAndFilters(t *testing.T) {
	s := seedTurns(t)
	ctx := context.Background()
	o, err := s.Outline(ctx, "s1", OutlineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if turnIDs(o) != "u0,u1,u2,sum,u3,u4" || o.Total != 6 || o.NextOffset != -1 {
		t.Fatalf("outline=%s total=%d next=%d", turnIDs(o), o.Total, o.NextOffset)
	}
	t0 := o.Turns[0]
	if !t0.BeforeBoundary || t0.Messages != 4 || t0.UserGist != "old request 0 about the parser" || t0.AssistantGist != "done with step 0" {
		t.Fatalf("turn0=%+v", t0)
	}
	if len(t0.Tools) != 2 || t0.Tools[0] != (ToolCount{"bash", 1}) || t0.Tools[1] != (ToolCount{"view", 1}) {
		t.Fatalf("tools=%+v", t0.Tools)
	}
	sum := o.Turns[3]
	if !sum.Summary || sum.BeforeBoundary || sum.Index != 3 {
		t.Fatalf("summary=%+v", sum)
	}
	t3 := o.Turns[4]
	// The notice joins the turn instead of starting one; gist is collapsed and cut.
	if t3.Messages != 4 || t3.BeforeBoundary || !strings.HasPrefix(t3.UserGist, "now fix the lexer please") ||
		len([]rune(t3.UserGist)) != outlineUserGist+3 || t3.Tools[0] != (ToolCount{"edit", 2}) {
		t.Fatalf("turn3=%+v", t3)
	}

	// Paging.
	o, _ = s.Outline(ctx, "s1", OutlineOptions{Limit: 2})
	if turnIDs(o) != "u0,u1" || o.NextOffset != 2 {
		t.Fatalf("page1=%s next=%d", turnIDs(o), o.NextOffset)
	}
	o, _ = s.Outline(ctx, "s1", OutlineOptions{Limit: 2, Offset: 4})
	if turnIDs(o) != "u3,u4" || o.NextOffset != -1 {
		t.Fatalf("last page=%s next=%d", turnIDs(o), o.NextOffset)
	}
	o, _ = s.Outline(ctx, "s1", OutlineOptions{Offset: -2})
	if turnIDs(o) != "u3,u4" || o.Offset != 4 {
		t.Fatalf("negative offset=%s off=%d", turnIDs(o), o.Offset)
	}
	o, _ = s.Outline(ctx, "s1", OutlineOptions{Offset: 99})
	if len(o.Turns) != 0 || o.Total != 6 {
		t.Fatalf("past end=%+v", o)
	}

	// Filters.
	o, _ = s.Outline(ctx, "s1", OutlineOptions{Region: RegionCompacted})
	if turnIDs(o) != "u0,u1,u2" {
		t.Fatalf("compacted=%s", turnIDs(o))
	}
	o, _ = s.Outline(ctx, "s1", OutlineOptions{Region: RegionActive})
	if turnIDs(o) != "sum,u3,u4" {
		t.Fatalf("active=%s", turnIDs(o))
	}
	o, _ = s.Outline(ctx, "s1", OutlineOptions{ToolName: "GREP"})
	if turnIDs(o) != "u3" || o.Turns[0].Index != 4 {
		t.Fatalf("tool filter=%s", turnIDs(o))
	}
	if _, err := s.Outline(ctx, "s1", OutlineOptions{Region: "middle"}); err == nil {
		t.Fatal("bad region accepted")
	}
	if o, _ := s.Outline(ctx, "nope", OutlineOptions{}); o.Total != 0 {
		t.Fatalf("unknown session=%+v", o)
	}
}

func TestSearchRegionToolNameAndWiden(t *testing.T) {
	s := seedTurns(t)
	ctx := context.Background()
	all := []string{"user", "assistant", "tool"}

	hits, err := s.Search(ctx, "s1", "parser", SearchOptions{Region: RegionActive})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Fatalf("active region leaked compacted hits: %s", ids(hits))
	}
	hits, _ = s.Search(ctx, "s1", "parser", SearchOptions{Region: RegionCompacted})
	if len(hits) != 3 {
		t.Fatalf("compacted=%s", ids(hits))
	}
	hits, _ = s.Search(ctx, "s1", "lexer", SearchOptions{Region: RegionActive})
	if ids(hits) != "u3" {
		t.Fatalf("active=%s", ids(hits))
	}
	if _, err := s.Search(ctx, "s1", "x", SearchOptions{Region: "middle"}); err == nil {
		t.Fatal("bad region accepted")
	}

	// tool_name restricts to messages calling/answering that tool and lists tools on hits.
	hits, _ = s.Search(ctx, "s1", "lexer", SearchOptions{ToolName: "grep"})
	if ids(hits) != "t3" || strings.Join(hits[0].Tools, ",") != "edit,grep" && strings.Join(hits[0].Tools, ",") != "grep,edit" {
		t.Fatalf("tool_name hits=%s tools=%v", ids(hits), hits)
	}
	if hits, _ = s.Search(ctx, "s1", "package", SearchOptions{ToolName: "bash", Roles: all}); len(hits) != 3 {
		t.Fatalf("bash+package=%s", ids(hits))
	}
	if hits, _ = s.Search(ctx, "s1", "lexer", SearchOptions{ToolName: "bash"}); len(hits) != 0 {
		t.Fatalf("wrong tool matched: %s", ids(hits))
	}

	// Auto-widening: "package" lives only in tool results.
	hits, widened, err := SearchAutoWiden(ctx, s, "s1", "package", SearchOptions{})
	if err != nil || !widened || len(hits) != 3 || hits[0].Role != "tool" {
		t.Fatalf("widen hits=%s widened=%v err=%v", ids(hits), widened, err)
	}
	if _, widened, _ = SearchAutoWiden(ctx, s, "s1", "lexer", SearchOptions{}); widened {
		t.Fatal("widened although user/assistant matched")
	}
	if _, widened, _ = SearchAutoWiden(ctx, s, "s1", "package", SearchOptions{Roles: []string{"user"}}); widened {
		t.Fatal("widened although roles were chosen")
	}
}

func TestReadOffsetContinuation(t *testing.T) {
	conn := openDB(t, 0)
	ctx := context.Background()
	newSession(t, conn, "s1")
	s := NewSQLiteSearcher(conn)
	body := strings.Repeat("a", FullExcerptCap) + "MIDDLE" + strings.Repeat("b", 3000) + "ñEND"
	addMsg(t, conn, "s1", "prev", "user", textParts("before"), 9)
	addMsg(t, conn, "s1", "big", "tool", parts(toolResult("bash", body)), 10)
	total := len([]rune("[tool result] bash: " + body))

	ex, err := s.Read(ctx, "s1", "big", ReadOptions{Full: true})
	if err != nil || len(ex) != 2 {
		t.Fatalf("read=%v err=%v", ex, err)
	}
	first := ex[1]
	if !first.Truncated || first.Offset != 0 || first.Total != total || len([]rune(first.Text)) != FullExcerptCap {
		t.Fatalf("first=%+v", first)
	}
	ex, err = s.Read(ctx, "s1", "big", ReadOptions{Offset: FullExcerptCap})
	if err != nil || len(ex) != 1 {
		t.Fatalf("continuation=%v err=%v", ex, err)
	}
	cont := ex[0]
	if cont.Truncated || cont.Offset != FullExcerptCap || !strings.Contains(cont.Text, "MIDDLE") || !strings.HasSuffix(cont.Text, "ñEND") ||
		cont.Offset+len([]rune(cont.Text)) != total {
		t.Fatalf("cont=%+v", cont.Offset)
	}
	if _, err := s.Read(ctx, "s1", "big", ReadOptions{Offset: total}); err == nil {
		t.Fatal("offset past end accepted")
	}
	if _, err := s.Read(ctx, "s1", "big", ReadOptions{Offset: -1}); err == nil {
		t.Fatal("negative offset accepted")
	}
	if _, err := s.Read(ctx, "s1", "nope", ReadOptions{Offset: 5}); err == nil {
		t.Fatal("unknown message accepted")
	}
}
