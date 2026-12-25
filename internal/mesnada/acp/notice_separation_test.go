package acp

import (
	"bytes"
	"context"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/message"
	acpsdk "github.com/madeindigio/acp-go-sdk"
)

// runNoticeStream feeds events through processAgentEventStream and returns the
// agent_message_chunk records the client received.
func runNoticeStream(t *testing.T, events ...AgentEvent) []acpUpdateRecord {
	t.Helper()
	ctx := context.Background()
	sessions := newMockSessionService()
	agent := NewPandoACPAgent("1.0.0-test", "/tmp", log.New(io.Discard, "", 0), &mockAgentService{currentModel: "coder-model"}, sessions, nil)
	var updates bytes.Buffer
	agent.conn = acpsdk.NewAgentSideConnection(NewSimpleACPAgent("1.0.0-test", log.New(io.Discard, "", 0)), &updates, bytes.NewReader(nil))
	sid := "pando-session-notices"
	sessions.sessions[sid] = ACPSessionInfo{ID: sid, Title: "t"}
	acpSession := NewACPServerSession(acpsdk.SessionId(sid), "/tmp", agent.conn, sid)
	agent.sessions[acpsdk.SessionId(sid)] = acpSession

	ch := make(chan AgentEvent, len(events))
	for _, e := range events {
		ch <- e
	}
	close(ch)
	if _, err := agent.processAgentEventStream(ctx, acpSession, ch); err != nil {
		t.Fatalf("processAgentEventStream: %v", err)
	}
	var out []acpUpdateRecord
	for _, r := range decodeSessionUpdateRecords(t, updates.String()) {
		if r.Kind == "agent_message_chunk" {
			out = append(out, r)
		}
	}
	return out
}

func chunkTexts(records []acpUpdateRecord) []string {
	texts := make([]string, len(records))
	for i, r := range records {
		texts[i] = r.Text
	}
	return texts
}

func sysMsg(text string) AgentEvent {
	return AgentEvent{Type: AgentEventTypeSystemMessage, SystemMessage: text}
}

func delta(text, id string) AgentEvent {
	return AgentEvent{Type: AgentEventTypeContentDelta, Delta: text, MessageID: id}
}

func TestNoticeSeparation_NoticeThenNotice(t *testing.T) {
	got := chunkTexts(runNoticeStream(t,
		sysMsg("✉ agentd message #3 from human:sevir"),
		sysMsg("🧠 Context enrichment agent gathering project context..."),
		sysMsg("✓ Context enrichment done — no additional context found.\n"),
	))
	want := []string{
		"✉ agentd message #3 from human:sevir",
		"\n\n🧠 Context enrichment agent gathering project context...",
		"\n\n✓ Context enrichment done — no additional context found.",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
}

func TestNoticeSeparation_TextNoticeText(t *testing.T) {
	recs := runNoticeStream(t,
		delta("Hello", "m1"),
		delta(" world", "m1"),
		sysMsg("Context filter: kept 1/2"),
		delta("More", "m1"),
		delta(" text", "m1"),
	)
	got := chunkTexts(recs)
	want := []string{"Hello", " world", "\n\nContext filter: kept 1/2", "\n\nMore", " text"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
	for _, r := range recs {
		if r.MessageID != "m1" {
			t.Fatalf("messageId changed: %+v", recs)
		}
	}
}

func TestNoticeSeparation_RespectsExistingNewlines(t *testing.T) {
	got := chunkTexts(runNoticeStream(t,
		delta("Line\n", "m1"),
		sysMsg("Notice"),
		delta("\nNext", "m1"),
	))
	want := []string{"Line\n", "\nNotice", "\n\nNext"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
}

func TestNoticeSeparation_NoticeAtMessageStart(t *testing.T) {
	got := chunkTexts(runNoticeStream(t,
		delta("old message", "m1"),
		delta("x", "m2"), // a new message resets the tracking
		sysMsg("ignored"),
	))
	if got[2] != "\n\nignored" {
		t.Fatalf("notice after text in m2 = %q", got[2])
	}
	got = chunkTexts(runNoticeStream(t, sysMsg("First notice"), delta("Answer", "m1")))
	if got[0] != "First notice" {
		t.Fatalf("notice at message start got leading newlines: %q", got[0])
	}
	// The answer starts a new messageId, so it is not padded either.
	if got[1] != "Answer" {
		t.Fatalf("answer in a new message padded: %q", got[1])
	}
}

func TestNoticeSeparation_CompactionUnchanged(t *testing.T) {
	got := chunkTexts(runNoticeStream(t,
		sysMsg("Auto-compacting context"),
		sysMsg("Context compacted"),
	))
	want := []string{"Compacting...", "\n\nCompacting completed."}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
}

func TestNoticeSeparation_StandaloneNoticeUnchanged(t *testing.T) {
	recs := runNoticeStream(t,
		delta("Hello", "m1"),
		AgentEvent{Type: AgentEventTypeSystemMessage, SystemMessage: "Resuming - a delegated task reported its result.", MessageID: "notice-1"},
		delta(" again", "m1"),
	)
	got := chunkTexts(recs)
	want := []string{"Hello", "Resuming - a delegated task reported its result.", " again"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
	if recs[1].MessageID != "notice-1" {
		t.Fatalf("standalone notice id = %q", recs[1].MessageID)
	}
}

func TestReplayRoutingNoticesSeparated(t *testing.T) {
	enableAutoModeForTest(t, true)
	ctx := context.Background()
	sessions := newMockSessionService()
	sid := "pando-session-replay-notices"
	sessions.sessions[sid] = ACPSessionInfo{ID: sid, Title: "t"}
	sessions.messages = map[string][]message.Message{sid: {
		{ID: "a1", Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "hello"}}},
	}}
	second := "Auto: plan → claude-opus (p=0.80, 20 ms)"
	svc := &mockAgentService{currentModel: "coder-model", lastRunMessages: []string{testRoutingNotice, second}}
	replayed := &syncBuffer{}
	agent := NewPandoACPAgent("1.0.0-test", "/tmp", log.New(io.Discard, "", 0), svc, sessions, nil)
	agent.conn = acpsdk.NewAgentSideConnection(NewSimpleACPAgent("1.0.0-test", log.New(io.Discard, "", 0)), replayed, bytes.NewReader(nil))
	if _, err := agent.LoadSession(ctx, acpsdk.LoadSessionRequest{SessionId: acpsdk.SessionId(sid), Cwd: "/tmp"}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	var texts []string
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		texts = texts[:0]
		for _, r := range decodeSessionUpdateRecords(t, replayed.String()) {
			if r.Kind == "agent_message_chunk" {
				texts = append(texts, r.Text)
			}
		}
		if len(texts) >= 3 {
			break
		}
	}
	want := []string{"hello", testRoutingNotice, "\n\n" + second}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("replayed chunks = %q, want %q", texts, want)
	}
}

// A non-streaming provider sends no content deltas, only the final response.
// A notice sent earlier in the turn (context enricher, routing) must not make
// processAgentResponse believe the answer was already streamed.
func TestNoticeDoesNotSuppressNonStreamingResponse(t *testing.T) {
	resp := AgentEvent{Type: AgentEventTypeResponse, Message: message.Message{
		ID:    "a1",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "Full answer"}},
	}}
	got := chunkTexts(runNoticeStream(t,
		sysMsg("🧠 Context enrichment agent gathering project context..."),
		sysMsg("✓ Context enrichment done — no additional context found."),
		resp,
	))
	want := []string{
		"🧠 Context enrichment agent gathering project context...",
		"\n\n✓ Context enrichment done — no additional context found.",
		"Full answer",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
}

// Same, with the notice sent under the response's own messageId (a notice
// arriving after a delta-less tool round-trip reuses the previous id).
func TestNoticeThenNonStreamingResponseSameIDSeparated(t *testing.T) {
	first := AgentEvent{Type: AgentEventTypeResponse, Message: message.Message{
		ID: "a1", Role: message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "Part one"}},
	}}
	second := AgentEvent{Type: AgentEventTypeResponse, Message: message.Message{
		ID: "a1", Role: message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "Part two"}},
	}}
	got := chunkTexts(runNoticeStream(t, first, sysMsg("Notice"), second))
	want := []string{"Part one", "\n\nNotice", "\n\nPart two"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("chunks = %q, want %q", got, want)
	}
}
