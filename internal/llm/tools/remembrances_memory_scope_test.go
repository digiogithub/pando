package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/rag/kb"
)

// TestAMemoryScopeMeansTheSameWithAndWithoutItsSlash: models write both. Without
// the slash the memory was stored under "memory/userkey.md" with a scope that
// neither recall nor an extension replicating "user/" recognised.
func TestAMemoryScopeMeansTheSameWithAndWithoutItsSlash(t *testing.T) {
	for i, scope := range []string{"user", "user/", " /user/ ", ""} {
		t.Run(scope, func(t *testing.T) {
			store := openMemoryTestStore(t)
			var events []kb.WriteEvent
			store.SetWriteObserver(func(_ context.Context, ev kb.WriteEvent) { events = append(events, ev) })
			ctx := context.Background()

			input := fmt.Sprintf(`{"content":"prefers tabs","key":"indent%d","scope":%q}`, i, scope)
			if resp, err := NewRememberTool(store, 30).Run(ctx, ToolCall{Input: input}); err != nil || resp.IsError {
				t.Fatalf("remember: %v %s", err, resp.Content)
			}
			want := fmt.Sprintf("memory/user/indent%d.md", i)
			if len(events) != 1 || events[0].FilePath != want || events[0].Scope != "user/" {
				t.Fatalf("event = %+v, want %s in user/", events, want)
			}
			for _, asked := range []string{"user", "user/"} {
				resp, err := NewRecallTool(store, 30).Run(ctx, ToolCall{Input: fmt.Sprintf(`{"query":"zzz","scope":%q}`, asked)})
				if err != nil || !strings.Contains(resp.Content, "prefers tabs") {
					t.Errorf("recall in %q: %v %s", asked, err, resp.Content)
				}
			}
		})
	}
}
