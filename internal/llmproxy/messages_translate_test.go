package llmproxy

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

type fakeStreamProvider struct {
	events []provider.ProviderEvent
	delay  time.Duration
}

func (f *fakeStreamProvider) SendMessages(context.Context, []message.Message, []tools.BaseTool) (*provider.ProviderResponse, error) {
	return nil, nil
}

func (f *fakeStreamProvider) StreamResponse(ctx context.Context, _ []message.Message, _ []tools.BaseTool) <-chan provider.ProviderEvent {
	ch := make(chan provider.ProviderEvent)
	go func() {
		defer close(ch)
		for _, e := range f.events {
			if f.delay > 0 {
				time.Sleep(f.delay)
			}
			select {
			case ch <- e:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch
}

func (f *fakeStreamProvider) Model() models.Model { return models.Model{} }

type sseEvent struct {
	name string
	data map[string]any
}

func runStream(t *testing.T, events []provider.ProviderEvent, opts streamOptions) []sseEvent {
	t.Helper()
	rec := httptest.NewRecorder()
	s := &LLMProxyServer{}
	opts.msgID, opts.modelID = "msg_1", "m"
	s.streamAnthropicMessages(context.Background(), rec, &fakeStreamProvider{events: events}, nil, nil, opts)

	var out []sseEvent
	var name string
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			var d map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &d); err != nil {
				t.Fatalf("bad data line %q: %v", line, err)
			}
			out = append(out, sseEvent{name, d})
		}
	}
	return out
}

func eventNames(evs []sseEvent) string {
	var names []string
	for _, e := range evs {
		n := e.name
		if e.name == "content_block_start" {
			n += ":" + e.data["content_block"].(map[string]any)["type"].(string)
		}
		if e.name == "content_block_delta" {
			n = "delta:" + e.data["delta"].(map[string]any)["type"].(string)
		}
		names = append(names, n)
	}
	return strings.Join(names, ",")
}

func TestStreamThinkingTextAndStreamedTool(t *testing.T) {
	evs := runStream(t, []provider.ProviderEvent{
		{Type: provider.EventThinkingDelta, Thinking: "hmm"},
		{Type: provider.EventContentDelta, Content: "Hi"},
		{Type: provider.EventToolUseStart, ToolCall: &message.ToolCall{ID: "t1", Name: "Read"}},
		{Type: provider.EventToolUseDelta, ToolCall: &message.ToolCall{ID: "t1", Input: `{"path":`}},
		{Type: provider.EventToolUseDelta, ToolCall: &message.ToolCall{ID: "t1", Input: `"a"}`}},
		{Type: provider.EventToolUseStop, ToolCall: &message.ToolCall{ID: "t1"}},
		{Type: provider.EventComplete, Response: &provider.ProviderResponse{
			ToolCalls:    []message.ToolCall{{ID: "t1", Name: "Read", Input: `{"path":"a"}`}},
			FinishReason: message.FinishReasonToolUse,
			Usage:        provider.TokenUsage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 7},
		}},
	}, streamOptions{thinking: true, inputEstimate: 42})

	want := "message_start,content_block_start:thinking,delta:thinking_delta,delta:signature_delta,content_block_stop," +
		"content_block_start:text,delta:text_delta,content_block_stop," +
		"content_block_start:tool_use,delta:input_json_delta,delta:input_json_delta,content_block_stop," +
		"message_delta,message_stop"
	if got := eventNames(evs); got != want {
		t.Fatalf("events:\n got %s\nwant %s", got, want)
	}
	start := evs[0].data["message"].(map[string]any)["usage"].(map[string]any)
	if start["input_tokens"].(float64) != 42 {
		t.Fatalf("message_start input_tokens = %v, want estimate 42", start["input_tokens"])
	}
	// Block indexes increase 0,1,2.
	for i, idx := range []int{1, 5, 8} {
		if got := evs[idx].data["index"].(float64); int(got) != i {
			t.Fatalf("block %d index = %v", i, got)
		}
	}
	md := evs[len(evs)-2].data
	if md["delta"].(map[string]any)["stop_reason"] != "tool_use" {
		t.Fatalf("stop_reason = %v", md["delta"])
	}
	usage := md["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 10 || usage["cache_read_input_tokens"].(float64) != 7 {
		t.Fatalf("usage = %v", usage)
	}
}

func TestStreamDropsThinkingUnlessRequestedAndEmitsLateTools(t *testing.T) {
	evs := runStream(t, []provider.ProviderEvent{
		{Type: provider.EventThinkingDelta, Thinking: "hidden"},
		{Type: provider.EventContentDelta, Content: "ok"},
		{Type: provider.EventComplete, Response: &provider.ProviderResponse{
			ToolCalls: []message.ToolCall{{ID: "t9", Name: "Bash", Input: `{"cmd":"ls"}`}},
		}},
	}, streamOptions{})
	want := "message_start,content_block_start:text,delta:text_delta,content_block_stop," +
		"content_block_start:tool_use,delta:input_json_delta,content_block_stop,message_delta,message_stop"
	if got := eventNames(evs); got != want {
		t.Fatalf("events:\n got %s\nwant %s", got, want)
	}
}

func TestStreamStopSequenceSplitAcrossDeltas(t *testing.T) {
	evs := runStream(t, []provider.ProviderEvent{
		{Type: provider.EventContentDelta, Content: "hello EN"},
		{Type: provider.EventContentDelta, Content: "D tail"},
		{Type: provider.EventComplete, Response: &provider.ProviderResponse{}},
	}, streamOptions{stops: []string{"END"}})
	var text strings.Builder
	for _, e := range evs {
		if e.name == "content_block_delta" {
			text.WriteString(e.data["delta"].(map[string]any)["text"].(string))
		}
	}
	if text.String() != "hello " {
		t.Fatalf("text = %q, want %q", text.String(), "hello ")
	}
	md := evs[len(evs)-2].data["delta"].(map[string]any)
	if md["stop_reason"] != "stop_sequence" || md["stop_sequence"] != "END" {
		t.Fatalf("message_delta = %v", md)
	}
}

func TestStopScannerKeepsRunesWhole(t *testing.T) {
	sc := newStopScanner([]string{"XYZ"})
	var b strings.Builder
	for _, chunk := range []string{"añ", "ño", "ñ"} {
		out, _, _ := sc.push(chunk)
		b.WriteString(out)
	}
	b.WriteString(sc.flush())
	if want := "añ" + "ño" + "ñ"; b.String() != want {
		t.Fatalf("got %q", b.String())
	}
}

func TestToolChoiceAndSystemAndToolResultImages(t *testing.T) {
	defs := []anthropicToolDef{{Name: "a"}, {Name: "b"}}
	if got := applyToolChoice(defs, json.RawMessage(`{"type":"none"}`)); got != nil {
		t.Fatalf("none kept %v", got)
	}
	if got := applyToolChoice(defs, json.RawMessage(`{"type":"tool","name":"b"}`)); len(got) != 1 || got[0].Name != "b" {
		t.Fatalf("tool choice = %v", got)
	}
	if got := applyToolChoice(defs, json.RawMessage(`{"type":"any"}`)); len(got) != 2 {
		t.Fatalf("any = %v", got)
	}

	png := base64.StdEncoding.EncodeToString([]byte("PNGDATA"))
	msgs := []anthropicInputMessage{
		{Role: "system", Content: json.RawMessage(`"inline rules"`)},
		{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + png + `"}}]}]`)},
	}
	if got := joinSystem("main", anthropicInlineSystem(msgs)); got != "main\n\ninline rules" {
		t.Fatalf("system = %q", got)
	}
	internal := anthropicMessagesToInternal(msgs)
	if len(internal) != 1 || internal[0].Role != message.Tool {
		t.Fatalf("messages = %+v", internal)
	}
	tr := internal[0].Parts[0].(message.ToolResult)
	if len(tr.Images) != 1 || string(tr.Images[0].Data) != "PNGDATA" || tr.Images[0].MIMEType != "image/png" {
		t.Fatalf("tool result images = %+v", tr.Images)
	}
	if tr.Content == "" {
		t.Fatal("image-only tool result needs a text placeholder")
	}
	if !thinkingRequested(json.RawMessage(`{"type":"adaptive"}`)) || thinkingRequested(json.RawMessage(`{"type":"disabled"}`)) {
		t.Fatal("thinkingRequested")
	}
}

func TestSchemaWithoutPropertiesIsEmptyObject(t *testing.T) {
	for _, schema := range []any{map[string]any{"type": "object"}, map[string]any{"type": "object", "properties": nil}, nil} {
		if p := schemaToProxyTool("peers", "", schema).Info().Parameters; p == nil {
			t.Fatalf("schema %v: nil parameters", schema)
		}
	}
}

func TestUserTextBlocksMergeIntoOnePart(t *testing.T) {
	msgs := anthropicMessagesToInternal([]anthropicInputMessage{{Role: "user", Content: json.RawMessage(
		`[{"type":"text","text":"<system-reminder>ctx</system-reminder>"},{"type":"text","text":"the prompt"}]`)}})
	if len(msgs) != 1 {
		t.Fatalf("messages = %+v", msgs)
	}
	if got := msgs[0].Content().Text; got != "<system-reminder>ctx</system-reminder>\n\nthe prompt" {
		t.Fatalf("Content() = %q", got)
	}
}

func TestStreamSendsPingWhileUpstreamIsSilent(t *testing.T) {
	old := streamPingInterval
	streamPingInterval = 10 * time.Millisecond
	defer func() { streamPingInterval = old }()

	rec := httptest.NewRecorder()
	s := &LLMProxyServer{}
	prov := &fakeStreamProvider{delay: 60 * time.Millisecond, events: []provider.ProviderEvent{
		{Type: provider.EventContentDelta, Content: "hi"},
		{Type: provider.EventComplete, Response: &provider.ProviderResponse{FinishReason: "end_turn"}},
	}}
	s.streamAnthropicMessages(context.Background(), rec, prov, nil, nil, streamOptions{msgID: "msg_1", modelID: "m"})
	body := rec.Body.String()
	if !strings.Contains(body, "event: ping") {
		t.Fatalf("no ping event in stream:\n%s", body)
	}
	if !strings.Contains(body, "event: message_stop") {
		t.Fatalf("stream did not finish:\n%s", body)
	}
}

func TestRewriteModelDropsSafeguardsOnlyWithoutItsBeta(t *testing.T) {
	body := []byte(`{"model":"claude-x","safeguards":{"a":1},"messages":[]}`)
	kept, err := rewriteModel(body, "up-model", !containsBeta([]string{"x", safeguardsBeta}, safeguardsBeta))
	if err != nil || !strings.Contains(string(kept), `"safeguards"`) || !strings.Contains(string(kept), `"up-model"`) {
		t.Fatalf("safeguards should travel with its beta: %s %v", kept, err)
	}
	dropped, err := rewriteModel(body, "up-model", !containsBeta([]string{copilotBetaForTest}, safeguardsBeta))
	if err != nil || strings.Contains(string(dropped), `"safeguards"`) {
		t.Fatalf("safeguards should be dropped with its beta: %s %v", dropped, err)
	}
}

const copilotBetaForTest = "some-other-beta"

func TestRequestedEffortMapsThinkingToModelLevels(t *testing.T) {
	m := models.Model{ID: "gpt-5", APIModel: "gpt-5", Provider: models.ProviderOpenAI, CanReason: true}
	cases := []struct {
		thinking, oc, want string
	}{
		{`{"type":"enabled","budget_tokens":1024}`, ``, "low"},
		{`{"type":"enabled","budget_tokens":8000}`, ``, "medium"},
		{`{"type":"enabled","budget_tokens":32000}`, ``, "high"},
		{`{"type":"adaptive"}`, `{"effort":"medium"}`, "medium"},
		{`{"type":"disabled"}`, ``, ""},
		{``, ``, ""},
	}
	for _, c := range cases {
		got := requestedEffort(m, json.RawMessage(c.thinking), json.RawMessage(c.oc))
		if got != c.want {
			t.Errorf("thinking=%s oc=%s: got %q want %q", c.thinking, c.oc, got, c.want)
		}
	}
	if got := requestedEffort(models.Model{Provider: models.ProviderOpenAI}, json.RawMessage(`{"type":"enabled","budget_tokens":32000}`), nil); got != "" {
		t.Errorf("non-reasoning model got %q", got)
	}
	if got := closestEffort(m, "max"); got == "" {
		t.Errorf("max should fall back to a supported level")
	}
}
