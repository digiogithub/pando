package chat

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/digiogithub/pando/internal/message"
)

func withMinimal(t *testing.T) {
	t.Helper()
	SetMinimalMode(true)
	SetPlainMode(true)
	t.Cleanup(func() { SetMinimalMode(false); SetPlainMode(false) })
}

func newMinimalCmp(busy bool, msgs ...message.Message) *messagesCmp {
	m := &messagesCmp{
		cachedContent: map[string]cacheItem{},
		committed:     map[string]bool{},
		width:         60,
		height:        20,
		messages:      msgs,
		busyFn:        func() bool { return busy },
	}
	return m
}

func userMsg(id, text string) message.Message {
	return message.Message{ID: id, Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: text}}}
}

func finishedAssistant(id, text string, calls ...message.ToolCall) message.Message {
	parts := []message.ContentPart{message.TextContent{Text: text}}
	for _, c := range calls {
		parts = append(parts, c)
	}
	parts = append(parts, message.Finish{Reason: message.FinishReasonEndTurn, Time: 1})
	return message.Message{ID: id, Role: message.Assistant, Parts: parts}
}

func toolResultMsg(id, callID string) message.Message {
	return message.Message{ID: id, Role: message.Tool, Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: callID, Name: "bash", Content: "ok"},
	}}
}

func TestMinimalFrontierBusy(t *testing.T) {
	withMinimal(t)
	call := message.ToolCall{ID: "c1", Name: "bash", Input: "{}", Finished: true}
	streaming := message.Message{ID: "a2", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "partial"}}}
	m := newMinimalCmp(true,
		userMsg("u1", "hello"),
		finishedAssistant("a1", "calling tool", call), // tool call without result yet
	)

	got := m.commitFrontier()
	if !strings.Contains(got, "hello") {
		t.Fatalf("user message must commit: %q", got)
	}
	if strings.Contains(got, "calling tool") {
		t.Fatalf("assistant with pending tool call must not commit: %q", got)
	}
	if m.commitCursor != 1 {
		t.Fatalf("cursor = %d, want 1", m.commitCursor)
	}

	// The tool result arrives: assistant and tool message commit, streaming one does not.
	m.messages = append(m.messages, toolResultMsg("t1", "c1"), streaming)
	got = m.commitFrontier()
	if !strings.Contains(got, "calling tool") || strings.Contains(got, "hello") {
		t.Fatalf("expected only the assistant block, got %q", got)
	}
	if m.commitCursor != 3 || m.committed["a2"] {
		t.Fatalf("cursor=%d committed(a2)=%v", m.commitCursor, m.committed["a2"])
	}
}

func TestMinimalFrontierPrintOnce(t *testing.T) {
	withMinimal(t)
	m := newMinimalCmp(true, userMsg("u1", "hello"), finishedAssistant("a1", "done"))
	if first := m.commitFrontier(); first == "" {
		t.Fatal("first commit empty")
	}
	if again := m.commitFrontier(); again != "" {
		t.Fatalf("second commit must be empty, got %q", again)
	}
	// Even with the cursor rewound, committed IDs are never re-emitted.
	m.commitCursor = 0
	if again := m.commitFrontier(); again != "" {
		t.Fatalf("rewound cursor re-emitted: %q", again)
	}
}

func TestMinimalFrontierIdleCommitsEverything(t *testing.T) {
	withMinimal(t)
	unfinished := message.Message{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "cut off"}}}
	m := newMinimalCmp(false, userMsg("u1", "hi"), unfinished)
	got := m.commitFrontier()
	if !strings.Contains(got, "cut off") || m.commitCursor != 2 {
		t.Fatalf("idle session must commit everything: cursor=%d %q", m.commitCursor, got)
	}
}

func TestMinimalFrontierStopsAtFirstBlocked(t *testing.T) {
	withMinimal(t)
	streaming := message.Message{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "typing"}}}
	m := newMinimalCmp(true, streaming, userMsg("u2", "queued"))
	if got := m.commitFrontier(); got != "" {
		t.Fatalf("nothing may commit behind an unfinished message, got %q", got)
	}
}

func TestMinimalHeaderAndClear(t *testing.T) {
	withMinimal(t)
	m := newMinimalCmp(false, userMsg("u1", "hi"))
	m.resetCommitted(minimalSeparator("session: demo", m.width))
	got := m.commitFrontier()
	if !strings.HasPrefix(got, "-- session: demo ") {
		t.Fatalf("header missing: %q", got)
	}
	if m.pendingHeader != "" {
		t.Fatal("header must print once")
	}
	m.Update(SessionClearedMsg{})
	if len(m.committed) != 0 || m.commitCursor != 0 {
		t.Fatal("clear must reset the frontier")
	}
}

func TestMinimalLiveViewShowsOnlyTail(t *testing.T) {
	withMinimal(t)
	streaming := message.Message{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "streaming now"}}}
	m := newMinimalCmp(true, userMsg("u1", "old question"), streaming)
	m.flushCmd()
	m.renderView()
	live := ansi.Strip(m.View())
	if strings.Contains(live, "old question") {
		t.Fatalf("committed message leaked into the live region: %q", live)
	}
	if !strings.Contains(live, "streaming now") {
		t.Fatalf("tail missing from the live region: %q", live)
	}
}

func TestCapTail(t *testing.T) {
	SetPlainMode(true)
	defer SetPlainMode(false)
	lines := make([]string, 10)
	for i := range lines {
		lines[i] = "l" + string(rune('0'+i))
	}
	got := capTail(strings.Join(lines, "\n"), 4)
	rows := strings.Split(got, "\n")
	if len(rows) != 4 || rows[0] != "... 7 lines above" || rows[3] != "l9" {
		t.Fatalf("capTail = %q", got)
	}
	short := strings.Join(lines[:3], "\n")
	if capTail(short, 4) != short {
		t.Fatal("short tail must be untouched")
	}
}

func TestCleanBlockTrimsPadding(t *testing.T) {
	got := cleanBlock("abc   \n   \nd  ")
	if got != "abc\n\nd" {
		t.Fatalf("cleanBlock = %q", got)
	}
}

func TestNonMinimalViewUnchanged(t *testing.T) {
	SetMinimalMode(false)
	m := newMinimalCmp(false)
	m.messages = nil
	m.viewport.Width, m.viewport.Height = 60, 18
	// Non-minimal View must not take the live path and Update must not print.
	if _, cmd := m.Update(NoticeMsg{Text: "x"}); cmd != nil {
		// spinner/batch cmds are fine; the notice must be stored, not printed
	}
	if len(m.notices) != 1 {
		t.Fatalf("non-minimal notice must be stored, got %d", len(m.notices))
	}
	if m.commitCursor != 0 || len(m.committed) != 0 {
		t.Fatal("non-minimal must not touch the commit frontier")
	}
}
