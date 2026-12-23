package agent

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/message"
)

func TestWorkingContextLimit(t *testing.T) {
	tests := []struct {
		name      string
		available int64
		threshold float64
		budget    int64
		want      int64
	}{
		{"1M window capped by budget", 1_000_000, 0.85, 200_000, 200_000},
		{"small window keeps fraction", 128_000, 0.85, 200_000, 108_800},
		{"budget disabled", 1_000_000, 0.85, 0, 850_000},
		{"default threshold", 100_000, 0, 0, 85_000},
		{"budget above fraction", 200_000, 0.5, 150_000, 100_000},
	}
	for _, tt := range tests {
		if got := workingContextLimit(tt.available, tt.threshold, tt.budget); got != tt.want {
			t.Errorf("%s: got %d, want %d", tt.name, got, tt.want)
		}
	}
}

func TestCompactionTriggerHonoursContextBudget(t *testing.T) {
	budget := func(v int64) func(a *config.Agent) {
		return func(a *config.Agent) {
			a.ContextWindowOverride = 1_000_000
			a.ContextBudgetTokens = &v
		}
	}
	env, _, _ := guardEnv(t, "s-budget-cap", budget(150_000))
	if at := env.a.autoCompactAt(); at != 150_000 {
		t.Fatalf("1M window with 150k budget: trigger %d, want 150000", at)
	}
	if w := env.a.workingWindowTokens(); w >= 1_000_000 || w < 150_000 {
		t.Fatalf("working window %d should shrink to budget/threshold", w)
	}

	env, _, _ = guardEnv(t, "s-budget-off", budget(0))
	reserved := int64(summaryOutputReservationTokens + summaryToolOverheadTokens)
	if at, want := env.a.autoCompactAt(), int64(float64(1_000_000-reserved)*0.85); at != want {
		t.Fatalf("budget 0 disables the cap: trigger %d, want %d", at, want)
	}
}

// ---- tool-result clearing ----

const clearTestLimit = 100_000 // trigger 60k, target 40k (estimated tokens)

func bigResult(i, size int) string {
	body := strings.Repeat(fmt.Sprintf("line %d of output\n", i), size/10+1)
	return fmt.Sprintf("[Response cached: 10 lines, %d bytes → cache_id: \"c-%d\" | tool: view]\n", size, i) + body[:size]
}

// toolStep returns an assistant tool call and its tool result message.
func toolStep(i, size int) []message.Message {
	callID := fmt.Sprintf("call-%d", i)
	return []message.Message{
		{ID: fmt.Sprintf("a-%d", i), Role: message.Assistant, Parts: []message.ContentPart{
			message.ToolCall{ID: callID, Name: "view", Input: fmt.Sprintf(`{"file_path": "pkg/file_%d.go"}`, i), Finished: true},
		}},
		{ID: fmt.Sprintf("t-%d", i), Role: message.Tool, Parts: []message.ContentPart{
			message.ToolResult{ToolCallID: callID, Name: "view", Content: bigResult(i, size)},
		}},
	}
}

func clearHistory(steps, size int) []message.Message {
	msgs := []message.Message{{ID: "u-0", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "do the work"}}}}
	for i := 0; i < steps; i++ {
		msgs = append(msgs, toolStep(i, size)...)
	}
	return msgs
}

func clearedIDs(msgs []message.Message) []string {
	var ids []string
	for _, m := range msgs {
		for _, tr := range m.ToolResults() {
			if strings.HasPrefix(tr.Content, "[tool result cleared") {
				ids = append(ids, tr.ToolCallID)
			}
		}
	}
	return ids
}

func TestToolClearingBelowTriggerIsNoop(t *testing.T) {
	st := &toolClearState{cleared: map[string]struct{}{}}
	msgs := clearHistory(20, 8000) // ~40k tokens < 60k trigger
	out, n := st.apply(msgs, toolClearParams{limit: clearTestLimit, historyTool: true})
	if n != 0 || len(clearedIDs(out)) != 0 {
		t.Fatalf("cleared %d results below the trigger", n)
	}
}

func TestToolClearingBatchedDeterministicAndStable(t *testing.T) {
	st := &toolClearState{cleared: map[string]struct{}{}}
	p := toolClearParams{limit: clearTestLimit, historyTool: true}
	msgs := clearHistory(32, 8000) // ~64k tokens: just past the 60k trigger
	orig := msgs[2].Parts[0].(message.ToolResult).Content

	out, n := st.apply(msgs, p)
	if n == 0 {
		t.Fatal("expected a first batch")
	}
	if est := estimateRequestTokens(out); est > int64(float64(clearTestLimit)*toolClearTargetFraction) {
		t.Fatalf("batch must clear down to the target: %d tokens left", est)
	}
	if msgs[2].Parts[0].(message.ToolResult).Content != orig {
		t.Fatal("input history was modified")
	}
	// Placeholders carry the recovery ids, oldest results go first.
	first := out[2].Parts[0].(message.ToolResult).Content
	for _, want := range []string{`session_history(message_id="t-0", full=true)`, `cache_read(cache_id="c-0")`, `view {"file_path": "pkg/file_0.go"}`} {
		if !strings.Contains(first, want) {
			t.Fatalf("placeholder %q lacks %q", first, want)
		}
	}

	// Growth that stays under the trigger: no new batch, identical prefix bytes.
	batches := 1
	prev := out
	for i := 32; i < 60; i++ {
		msgs = append(msgs, toolStep(i, 8000)...)
		next, n := st.apply(msgs, p)
		if n == 0 {
			if !reflect.DeepEqual(next[:len(prev)], prev) {
				t.Fatalf("step %d: request prefix changed without a new batch", i)
			}
		} else {
			batches++
			if est := estimateRequestTokens(next); est > int64(float64(clearTestLimit)*toolClearTargetFraction) {
				t.Fatalf("step %d: batch left %d tokens", i, est)
			}
		}
		prev = next
	}
	// 28 steps of ~2k tokens = 56k growth; each batch needs 20k of growth.
	if batches < 2 || batches > 4 {
		t.Fatalf("expected a few batches, got %d", batches)
	}

	// A fresh state replays the same decisions: clearing is deterministic.
	st2 := &toolClearState{cleared: map[string]struct{}{}}
	again, _ := st2.apply(clearHistory(32, 8000), p)
	if !reflect.DeepEqual(clearedIDs(again), clearedIDs(out)) {
		t.Fatal("same history must clear the same results")
	}
}

func TestToolClearingProtectsRecentAndCurrentStep(t *testing.T) {
	st := &toolClearState{cleared: map[string]struct{}{}}
	// Tiny limit: everything eligible would be cleared.
	msgs := clearHistory(12, 8000)
	out, _ := st.apply(msgs, toolClearParams{limit: 1000, historyTool: true})
	got := clearedIDs(out)
	if len(got) != 12-toolClearKeepRecent {
		t.Fatalf("cleared %v, want the %d oldest only", got, 12-toolClearKeepRecent)
	}
	for _, id := range got {
		var n int
		fmt.Sscanf(id, "call-%d", &n)
		if n >= 12-toolClearKeepRecent {
			t.Fatalf("recent result %s cleared", id)
		}
	}

	// The latest step (results the model has not answered yet) is never
	// cleared even when it is not among the recent ones by count.
	st = &toolClearState{cleared: map[string]struct{}{}}
	last := message.Message{ID: "t-last", Role: message.Tool}
	asst := message.Message{ID: "a-last", Role: message.Assistant}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("par-%d", i)
		asst.Parts = append(asst.Parts, message.ToolCall{ID: id, Name: "view", Input: "{}"})
		last.Parts = append(last.Parts, message.ToolResult{ToolCallID: id, Name: "view", Content: bigResult(100+i, 8000)})
	}
	msgs = append(clearHistory(2, 8000), asst, last)
	out, _ = st.apply(msgs, toolClearParams{limit: 1000, historyTool: true})
	for _, id := range clearedIDs(out) {
		if strings.HasPrefix(id, "par-") {
			t.Fatalf("current step result %s cleared", id)
		}
	}
}

func TestToolClearingSkipsSmallAndExcluded(t *testing.T) {
	st := &toolClearState{cleared: map[string]struct{}{}}
	msgs := clearHistory(0, 0)
	for i := 0; i < 20; i++ {
		step := toolStep(i, 1000) // below toolClearMinBytes
		if i%2 == 0 {
			step = toolStep(i, 8000)
			tr := step[1].Parts[0].(message.ToolResult)
			tr.Name = "todo_write"
			step[1].Parts[0] = tr
		}
		msgs = append(msgs, step...)
	}
	out, n := st.apply(msgs, toolClearParams{limit: 1000, historyTool: true})
	if n != 0 || len(clearedIDs(out)) != 0 {
		t.Fatalf("small or excluded results cleared: %v", clearedIDs(out))
	}
}

func TestToolClearingNoThrashWhenNothingToClear(t *testing.T) {
	// Big assistant text, small tool results: above the trigger but nothing
	// can be cleared. The attempt is recorded so the next steps do not retry
	// (and rewrite the prefix one result at a time) until the context grew by
	// the trigger-target gap.
	st := &toolClearState{cleared: map[string]struct{}{}}
	p := toolClearParams{limit: clearTestLimit, historyTool: true}
	msgs := []message.Message{{ID: "u", Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: strings.Repeat("x", 280_000)}}}}
	for i := 0; i < 10; i++ {
		msgs = append(msgs, toolStep(i, 8000)...)
	}
	_, n := st.apply(msgs, p)
	if n != 2 { // 10 results, 8 kept: only the 2 oldest can go
		t.Fatalf("first attempt cleared %d, want 2", n)
	}
	// Each new step makes one more old result eligible; no clearing per step.
	for i := 10; i < 15; i++ {
		msgs = append(msgs, toolStep(i, 8000)...)
		if _, n := st.apply(msgs, p); n != 0 {
			t.Fatalf("step %d: cleared %d without enough growth (thrash)", i, n)
		}
	}
}

func TestToolClearingWithoutHistoryTool(t *testing.T) {
	tr := message.ToolResult{ToolCallID: "x", Name: "bash", Content: "plain output"}
	got := clearedToolResult(tr, message.ToolCall{Input: "{\n  \"command\":   \"go test ./...\"\n}"}, "m1", false).Content
	if strings.Contains(got, "session_history") || !strings.Contains(got, "re-run the tool") || !strings.Contains(got, `bash { "command": "go test ./..." }`) {
		t.Fatalf("unexpected placeholder %q", got)
	}
}

func TestToolClearingUsesRealInputForOverhead(t *testing.T) {
	// 50k estimated tokens: below the 60k trigger on estimates alone, above it
	// once the provider reported 15k of fixed overhead for the last request.
	msgs := clearHistory(25, 8000)
	p := toolClearParams{limit: clearTestLimit, historyTool: true}
	st := &toolClearState{cleared: map[string]struct{}{}}
	if _, n := st.apply(msgs, p); n != 0 {
		t.Fatal("no overhead known yet: below the trigger")
	}
	p.lastPrompt = st.lastSentEstimate + 15_000
	if _, n := st.apply(msgs, p); n == 0 {
		t.Fatal("real input count above the trigger must clear")
	}
}
