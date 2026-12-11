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
}

func (f *fakeSearcher) Search(_ context.Context, sessionID, query string, o history.SearchOptions) ([]history.Hit, error) {
	f.gotSession, f.gotQuery, f.gotRoles = sessionID, query, o.Roles
	return []history.Hit{{MessageID: "m1", Role: "user", CreatedAt: time.Unix(0, 0), Snippet: "a [hit]", BeforeBoundary: true}}, nil
}

func (f *fakeSearcher) Read(_ context.Context, sessionID, messageID string, _ history.ReadOptions) ([]history.Excerpt, error) {
	f.gotSession, f.gotRead = sessionID, messageID
	return []history.Excerpt{{MessageID: messageID, Role: "user", Text: "hello"}}, nil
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
		"empty":     `{}`,
		"direction": `{"message_id":"m","direction":"up"}`,
		"role":      `{"query":"x","roles":["system"]}`,
		"badjson":   `{`,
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
