package tools

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/session/history"
)

type fakeSearcher struct {
	gotSession string
	gotQuery   string
	gotRead    string
	gotRoles   []string
	gotSearch  []history.SearchOptions
	gotReadOpt history.ReadOptions
	gotOutline history.OutlineOptions
	// toolOnly makes searches without the tool role return nothing.
	toolOnly bool
}

func (f *fakeSearcher) Search(_ context.Context, sessionID, query string, o history.SearchOptions) ([]history.Hit, error) {
	f.gotSession, f.gotQuery, f.gotRoles = sessionID, query, o.Roles
	f.gotSearch = append(f.gotSearch, o)
	if f.toolOnly {
		hasTool := false
		for _, r := range o.Roles {
			hasTool = hasTool || r == "tool"
		}
		if !hasTool {
			return nil, nil
		}
		return []history.Hit{{MessageID: "t1", Role: "tool", CreatedAt: time.Unix(0, 0), Snippet: "[disk] full", Tools: []string{"bash"}}}, nil
	}
	return []history.Hit{{MessageID: "m1", Role: "user", CreatedAt: time.Unix(0, 0), Snippet: "a [hit]", BeforeBoundary: true}}, nil
}

func (f *fakeSearcher) Read(_ context.Context, sessionID, messageID string, o history.ReadOptions) ([]history.Excerpt, error) {
	f.gotSession, f.gotRead, f.gotReadOpt = sessionID, messageID, o
	if o.Offset > 0 {
		return []history.Excerpt{{MessageID: messageID, Role: "tool", Text: "tail", Offset: o.Offset, Total: o.Offset + 4}}, nil
	}
	if messageID == "long" {
		return []history.Excerpt{{MessageID: messageID, Role: "tool", Text: "head", Truncated: true, Total: 50000}}, nil
	}
	return []history.Excerpt{{MessageID: messageID, Role: "user", Text: "hello"}}, nil
}

func (f *fakeSearcher) Outline(_ context.Context, sessionID string, o history.OutlineOptions) (history.Outline, error) {
	f.gotSession, f.gotOutline = sessionID, o
	if o.ToolName == "none" {
		return history.Outline{NextOffset: -1}, nil
	}
	return history.Outline{
		Turns: []history.Turn{
			{Index: 40, MessageID: "u40", CreatedAt: time.Unix(0, 0), Messages: 5, UserGist: "fix the lexer", AssistantGist: "fixed",
				BeforeBoundary: true, Tools: []history.ToolCount{{Name: "edit", Count: 3}, {Name: "bash", Count: 1}}},
			{Index: 41, MessageID: "cp", CreatedAt: time.Unix(0, 0), Summary: true, AssistantGist: "checkpoint"},
		},
		Total: 120, Offset: 40, NextOffset: 42,
	}, nil
}

func runHistoryTool(t *testing.T, tool BaseTool, ctx context.Context, input string) ToolResponse {
	t.Helper()
	resp, err := tool.Run(ctx, ToolCall{Name: SessionHistoryToolName, Input: input})
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestSessionHistoryTool(t *testing.T) {
	f := &fakeSearcher{}
	tool := &sessionHistoryTool{searcher: f}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "sess-A")

	r := runHistoryTool(t, tool, ctx, `{"query":"abc","roles":["tool"]}`)
	if r.IsError || !strings.Contains(r.Content, "message_id=m1") || !strings.Contains(r.Content, "[compacted]") {
		t.Fatalf("search: %+v", r)
	}
	if f.gotSession != "sess-A" || f.gotQuery != "abc" {
		t.Fatalf("got %+v", f)
	}
	r = runHistoryTool(t, tool, ctx, `{"message_id":"m9","session_id":"sess-B"}`)
	if r.IsError || !strings.Contains(r.Content, ">>> message_id=m9") || f.gotSession != "sess-A" {
		t.Fatalf("read: %+v session=%s", r, f.gotSession)
	}

	for name, in := range map[string]string{
		"region":    `{"query":"x","region":"middle"}`,
		"negoffset": `{"message_id":"m","offset":-3}`,
		"direction": `{"message_id":"m","direction":"up"}`,
		"role":      `{"query":"x","roles":["system"]}`,
		"badjson":   `[1]`,
	} {
		if r := runHistoryTool(t, tool, ctx, in); !r.IsError {
			t.Errorf("%s: expected error, got %q", name, r.Content)
		}
	}
	if r := runHistoryTool(t, tool, context.Background(), `{"query":"x"}`); !r.IsError {
		t.Error("missing session must error")
	}
	if r := runHistoryTool(t, &sessionHistoryTool{}, ctx, `{"query":"x"}`); !r.IsError {
		t.Error("nil searcher must error")
	}
}

type bigSearcher struct{ fakeSearcher }

func (b *bigSearcher) Read(_ context.Context, _, messageID string, _ history.ReadOptions) ([]history.Excerpt, error) {
	var ex []history.Excerpt
	for i := 0; i < 20; i++ {
		ex = append(ex, history.Excerpt{MessageID: messageID, Role: "user", Text: strings.Repeat("x", 12000)})
	}
	return ex, nil
}

func TestSessionHistoryOutputCap(t *testing.T) {
	tool := &sessionHistoryTool{searcher: &bigSearcher{}}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "s")
	r := runHistoryTool(t, tool, ctx, `{"message_id":"m","full":true,"limit":30}`)
	if n := len([]rune(r.Content)); n > sessionHistoryMaxChars+300 || !strings.Contains(r.Content, "output truncated") {
		t.Fatalf("absolute cap not applied: %d chars", n)
	}
	// 4000 tokens left => 25% => 4000 chars.
	small := WithRemainingContextBudget(ctx, 4000)
	r = runHistoryTool(t, tool, small, `{"message_id":"m","full":true,"limit":30}`)
	if n := len([]rune(r.Content)); n > 4000+300 || n < 3900 {
		t.Fatalf("budget cap not applied: %d chars", n)
	}
	// Nearly exhausted budget still returns the minimum useful amount.
	tiny := WithRemainingContextBudget(ctx, 10)
	r = runHistoryTool(t, tool, tiny, `{"message_id":"m","full":true,"limit":30}`)
	if n := len([]rune(r.Content)); n < sessionHistoryMinChars || n > sessionHistoryMinChars+300 {
		t.Fatalf("floor not applied: %d chars", n)
	}
}

func TestSessionHistoryOutlineMode(t *testing.T) {
	f := &fakeSearcher{}
	tool := &sessionHistoryTool{searcher: f}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "sess-A")

	r := runHistoryTool(t, tool, ctx, `{"offset":40,"limit":2,"region":"Compacted","tool_name":"edit"}`)
	if r.IsError {
		t.Fatal(r.Content)
	}
	if f.gotOutline != (history.OutlineOptions{Offset: 40, Limit: 2, Region: "compacted", ToolName: "edit"}) || f.gotSession != "sess-A" {
		t.Fatalf("opts=%+v", f.gotOutline)
	}
	for _, want := range []string{
		"entries 40-41 of 120",
		`turn=40 message_id=u40 time=1970-01-01T00:00:00Z [compacted] msgs=5 user: "fix the lexer" | 4 tool calls (edit x3, bash x1) | assistant: "fixed"`,
		`turn=41 message_id=cp time=1970-01-01T00:00:00Z [summary] "checkpoint"`,
		"Next page: offset=42",
		"region=compacted tool_name=edit",
	} {
		if !strings.Contains(r.Content, want) {
			t.Fatalf("missing %q in:\n%s", want, r.Content)
		}
	}
	if r = runHistoryTool(t, tool, ctx, `{"tool_name":"none"}`); r.IsError || !strings.Contains(r.Content, "No turns match tool_name=none") {
		t.Fatalf("empty outline: %+v", r)
	}
	// Negative offsets are valid for the outline.
	if r = runHistoryTool(t, tool, ctx, `{"offset":-40}`); r.IsError || f.gotOutline.Offset != -40 {
		t.Fatalf("negative outline offset: %+v", r)
	}
}

func TestSessionHistoryAutoWidenAndContinuation(t *testing.T) {
	f := &fakeSearcher{toolOnly: true}
	tool := &sessionHistoryTool{searcher: f}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "s")

	r := runHistoryTool(t, tool, ctx, `{"query":"disk full"}`)
	if r.IsError || len(f.gotSearch) != 2 || !strings.Contains(r.Content, "these hits come from tool calls and results") ||
		!strings.Contains(r.Content, "message_id=t1 role=tool time=1970-01-01T00:00:00Z tool=bash") {
		t.Fatalf("widen: calls=%d %s", len(f.gotSearch), r.Content)
	}
	// Explicit roles are respected: no second search.
	f.gotSearch = nil
	r = runHistoryTool(t, tool, ctx, `{"query":"disk full","roles":["user"]}`)
	if r.IsError || len(f.gotSearch) != 1 || !strings.Contains(r.Content, "No messages matched") {
		t.Fatalf("explicit roles: calls=%d %s", len(f.gotSearch), r.Content)
	}
	// region and tool_name reach the searcher.
	f.gotSearch = nil
	runHistoryTool(t, tool, ctx, `{"query":"x","region":"active","tool_name":"bash"}`)
	if got := f.gotSearch[0]; got.Region != "active" || got.ToolName != "bash" {
		t.Fatalf("search opts=%+v", got)
	}

	r = runHistoryTool(t, tool, ctx, `{"message_id":"long"}`)
	if !strings.Contains(r.Content, "[truncated at char 4 of 50000; continue with message_id=long offset=4 (or full=true for 12000 chars)]") {
		t.Fatalf("truncation note: %s", r.Content)
	}
	r = runHistoryTool(t, tool, ctx, `{"message_id":"long","offset":12000}`)
	if f.gotReadOpt.Offset != 12000 || !strings.Contains(r.Content, "chars=12000-12004 of 12004") || strings.Contains(r.Content, "truncated") {
		t.Fatalf("continuation: %s", r.Content)
	}
}

// rankedFake is a RankedSearcher: it records the ranking asked for and
// answers like a hybrid search that fell back to lexical.
type rankedFake struct {
	fakeSearcher
	gotRanking []string
}

func (f *rankedFake) SearchRanked(_ context.Context, sessionID, query string, o history.SearchOptions) ([]history.Hit, history.SearchInfo, error) {
	f.gotRanking = append(f.gotRanking, o.Ranking)
	if o.Ranking == history.RankingHybrid {
		return []history.Hit{{MessageID: "m7", Role: "tool", CreatedAt: time.Unix(0, 0), Snippet: "deep line", Offset: 8400, Tools: []string{"bash"}}},
			history.SearchInfo{Ranking: history.RankingHybrid, LexicalHits: 1}, nil
	}
	return []history.Hit{{MessageID: "m1", Role: "user", CreatedAt: time.Unix(0, 0), Snippet: "a [hit]"}},
		history.SearchInfo{Ranking: history.RankingLexical, LexicalHits: 1, Note: "semantic index still building for this session (3 of 9 messages embedded); results are lexical"}, nil
}

func TestSessionHistoryRanking(t *testing.T) {
	f := &rankedFake{}
	tool := &sessionHistoryTool{searcher: f}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "sess-A")

	r := runHistoryTool(t, tool, ctx, `{"query":"abc"}`)
	if r.IsError || !strings.Contains(r.Content, "(lexical ranking)") || !strings.Contains(r.Content, "Note: semantic index still building") {
		t.Fatalf("auto fallback: %+v", r)
	}
	r = runHistoryTool(t, tool, ctx, `{"query":"abc","ranking":"HYBRID"}`)
	if r.IsError || !strings.Contains(r.Content, "(hybrid ranking)") || !strings.Contains(r.Content, "tool=bash offset=8400") {
		t.Fatalf("hybrid: %+v", r)
	}
	if len(f.gotRanking) != 2 || f.gotRanking[0] != "" || f.gotRanking[1] != "hybrid" {
		t.Fatalf("rankings passed: %v", f.gotRanking)
	}
	if r = runHistoryTool(t, tool, ctx, `{"query":"abc","ranking":"vector"}`); !r.IsError || !strings.Contains(r.Content, "ranking must be") {
		t.Fatalf("invalid ranking: %+v", r)
	}
}

// treeFake is a fakeSearcher with one child session: hits and outlines name
// the session they were asked for.
type treeFake struct {
	fakeSearcher
	searched []string
	outlined []string
}

func (f *treeFake) Search(_ context.Context, sessionID, _ string, o history.SearchOptions) ([]history.Hit, error) {
	f.searched = append(f.searched, sessionID)
	return []history.Hit{{MessageID: "m-" + sessionID, Role: "assistant", CreatedAt: time.Unix(0, 0), Snippet: "[x] in " + sessionID}}, nil
}

func (f *treeFake) Outline(_ context.Context, sessionID string, o history.OutlineOptions) (history.Outline, error) {
	f.outlined = append(f.outlined, sessionID)
	f.gotOutline = o
	return history.Outline{Turns: []history.Turn{{MessageID: "u-" + sessionID, CreatedAt: time.Unix(0, 0), Messages: 1, UserGist: "go"}}, Total: 1, NextOffset: -1}, nil
}

func (f *treeFake) Descendants(_ context.Context, sessionID string, maxDepth, _ int) ([]history.SessionRef, error) {
	if sessionID != "sess-A" || maxDepth != history.MaxScopeDepth {
		return nil, nil
	}
	return []history.SessionRef{{ID: "child-1", Title: "Explore", ParentID: "sess-A", Depth: 1}}, nil
}

func (f *treeFake) MessageSession(_ context.Context, messageID string) (string, error) {
	return strings.TrimPrefix(messageID, "m-"), nil
}

func TestSessionHistoryScope(t *testing.T) {
	f := &treeFake{}
	tool := &sessionHistoryTool{searcher: f}
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "sess-A")

	r := runHistoryTool(t, tool, ctx, `{"query":"x","scope":"all"}`)
	if r.IsError || strings.Join(f.searched, ",") != "sess-A,child-1" ||
		!strings.Contains(r.Content, "session=sess-A (current session)") ||
		!strings.Contains(r.Content, `session=child-1 "Explore" (subagent, depth 1)`) {
		t.Fatalf("scope all: %v %s", f.searched, r.Content)
	}
	f.searched = nil
	r = runHistoryTool(t, tool, ctx, `{"query":"x","scope":"subagents"}`)
	if r.IsError || strings.Join(f.searched, ",") != "child-1" {
		t.Fatalf("scope subagents: %v %s", f.searched, r.Content)
	}
	// Default scope is unchanged: current session only.
	f.searched = nil
	runHistoryTool(t, tool, ctx, `{"query":"x"}`)
	if strings.Join(f.searched, ",") != "sess-A" {
		t.Fatalf("default scope searched %v", f.searched)
	}

	r = runHistoryTool(t, tool, ctx, `{"scope":"subagents"}`)
	if r.IsError || strings.Join(f.outlined, ",") != "child-1" || !strings.Contains(r.Content, `== session=child-1 "Explore" (subagent, depth 1) ==`) {
		t.Fatalf("scoped outline: %s", r.Content)
	}
	f.outlined = nil
	r = runHistoryTool(t, tool, ctx, `{"scope":"all"}`)
	if r.IsError || strings.Join(f.outlined, ",") != "sess-A,child-1" || f.gotOutline.Limit != scopedOutlineLimit {
		t.Fatalf("all outline: %v limit=%d", f.outlined, f.gotOutline.Limit)
	}
	f.outlined = nil
	r = runHistoryTool(t, tool, ctx, `{"scope":"all","child_session_id":"child-1","offset":5}`)
	if r.IsError || strings.Join(f.outlined, ",") != "child-1" || f.gotOutline.Offset != 5 || f.gotOutline.Limit != 0 {
		t.Fatalf("child outline: %v %+v", f.outlined, f.gotOutline)
	}

	r = runHistoryTool(t, tool, ctx, `{"message_id":"m-child-1","scope":"subagents"}`)
	if r.IsError || f.gotSession != "child-1" || !strings.Contains(r.Content, "From session=child-1") {
		t.Fatalf("scoped read: %s session=%s", r.Content, f.gotSession)
	}

	for name, in := range map[string]string{
		"badscope":       `{"query":"x","scope":"global"}`,
		"childNoScope":   `{"query":"x","child_session_id":"child-1"}`,
		"childOutside":   `{"query":"x","scope":"all","child_session_id":"other"}`,
		"readOutside":    `{"message_id":"m-other","scope":"all"}`,
		"noTreeSearcher": `{"query":"x","scope":"all"}`,
	} {
		tl := BaseTool(tool)
		if name == "noTreeSearcher" {
			tl = &sessionHistoryTool{searcher: &fakeSearcher{}}
		}
		if r := runHistoryTool(t, tl, ctx, in); !r.IsError {
			t.Errorf("%s: expected error, got %q", name, r.Content)
		}
	}
}
