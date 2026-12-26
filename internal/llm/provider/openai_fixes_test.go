package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	toolsPkg "github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// chatServer answers /chat/completions with the queued handlers (the last
// one repeats) and records each request body and headers.
type chatServer struct {
	*httptest.Server
	mu       sync.Mutex
	bodies   []map[string]any
	headers  []http.Header
	handlers []func(w http.ResponseWriter)
}

func newChatServer(t *testing.T, handlers ...func(w http.ResponseWriter)) *chatServer {
	t.Helper()
	cs := &chatServer{handlers: handlers}
	cs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		cs.mu.Lock()
		cs.bodies = append(cs.bodies, body)
		cs.headers = append(cs.headers, r.Header.Clone())
		idx := len(cs.bodies) - 1
		if idx >= len(cs.handlers) {
			idx = len(cs.handlers) - 1
		}
		h := cs.handlers[idx]
		cs.mu.Unlock()
		h(w)
	}))
	t.Cleanup(cs.Close)
	return cs
}

func (cs *chatServer) requests() int {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return len(cs.bodies)
}

func sseHandler(events ...string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		for _, e := range events {
			_, _ = io.WriteString(w, "data: "+e+"\n\n")
		}
	}
}

func statusHandler(status int, headers map[string]string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"message":"busy","type":"server_error"}}`)
	}
}

func testOpenAIClient(t *testing.T, url string, model models.Model, opts ...OpenAIOption) *openaiClient {
	t.Helper()
	setTestConfig(t)
	return newOpenAIClient(providerClientOptions{
		apiKey:        "k",
		model:         model,
		maxTokens:     1000,
		systemMessage: "sys",
		maxRetries:    3,
		openaiOptions: append([]OpenAIOption{WithOpenAIBaseURL(url)}, opts...),
	}).(*openaiClient)
}

func chatUser(text string) message.Message {
	return message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: text}}}
}

func collectChat(ch <-chan ProviderEvent) (content string, resp *ProviderResponse, err error) {
	for ev := range ch {
		switch ev.Type {
		case EventContentDelta:
			content += ev.Content
		case EventComplete:
			resp = ev.Response
		case EventError:
			err = ev.Error
		}
	}
	return
}

const doneChunk = `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`

func contentChunk(text string) string {
	b, _ := json.Marshal(text)
	return `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":` + string(b) + `}}]}`
}

func TestOpenAIStreamRetriesBeforeOutputOnly(t *testing.T) {
	// 503 with a tiny retry-after-ms, then a good stream: exactly one retry,
	// and no SDK-level retries on top (WithMaxRetries(0)).
	cs := newChatServer(t,
		statusHandler(503, map[string]string{"retry-after-ms": "1"}),
		sseHandler(contentChunk("hello"), doneChunk, "[DONE]"),
	)
	c := testOpenAIClient(t, cs.URL, models.Model{Provider: models.ProviderOpenAICompatible, APIModel: "m"})
	content, resp, err := collectChat(c.streamChat(context.Background(), []message.Message{chatUser("hi")}, nil))
	if err != nil || resp == nil || content != "hello" {
		t.Fatalf("content=%q resp=%v err=%v", content, resp, err)
	}
	if n := cs.requests(); n != 2 {
		t.Fatalf("requests = %d, want 2", n)
	}

	// A mid-stream error event after content was emitted must not retry:
	// the replacement stream would duplicate the text in the UI.
	cs2 := newChatServer(t,
		sseHandler(contentChunk("partial"), `{"error":{"message":"overloaded","type":"server_error","code":503}}`),
		sseHandler(contentChunk("partial"), doneChunk, "[DONE]"),
	)
	c2 := testOpenAIClient(t, cs2.URL, models.Model{Provider: models.ProviderOpenAICompatible, APIModel: "m"})
	content, _, err = collectChat(c2.streamChat(context.Background(), []message.Message{chatUser("hi")}, nil))
	if err == nil || content != "partial" {
		t.Fatalf("content=%q err=%v", content, err)
	}
	if n := cs2.requests(); n != 1 {
		t.Fatalf("requests = %d, want 1 (no retry after output)", n)
	}
}

func TestOpenAIStreamRetriesErrorEventBeforeOutput(t *testing.T) {
	cs := newChatServer(t,
		sseHandler(`{"error":{"message":"overloaded","type":"server_error","code":503}}`),
		sseHandler(contentChunk("ok"), doneChunk, "[DONE]"),
	)
	c := testOpenAIClient(t, cs.URL, models.Model{Provider: models.ProviderOpenAICompatible, APIModel: "m"})
	content, resp, err := collectChat(c.streamChat(context.Background(), []message.Message{chatUser("hi")}, nil))
	if err != nil || resp == nil || content != "ok" {
		t.Fatalf("content=%q resp=%v err=%v", content, resp, err)
	}
	if n := cs.requests(); n != 2 {
		t.Fatalf("requests = %d, want 2", n)
	}
}

func TestOpenAILengthDropsTruncatedToolCalls(t *testing.T) {
	truncated := `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"write","arguments":"{\"path\":\"a.go\",\"content\":\"pack"}}]}}]}`
	length := `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"length"}]}`
	cs := newChatServer(t, sseHandler(truncated, length, "[DONE]"))
	c := testOpenAIClient(t, cs.URL, models.Model{Provider: models.ProviderOpenAICompatible, APIModel: "m"})
	_, resp, err := collectChat(c.streamChat(context.Background(), []message.Message{chatUser("hi")}, nil))
	if err != nil || resp == nil {
		t.Fatalf("resp=%v err=%v", resp, err)
	}
	if resp.FinishReason != message.FinishReasonMaxTokens || len(resp.ToolCalls) != 0 {
		t.Fatalf("finish=%q calls=%d, want max_tokens and no calls", resp.FinishReason, len(resp.ToolCalls))
	}

	calls, finish := resolveToolCalls([]message.ToolCall{{ID: "a", Name: "ls", Input: `{"path":"."}`}}, message.FinishReasonMaxTokens)
	if finish != message.FinishReasonToolUse || len(calls) != 1 {
		t.Fatalf("a complete call survives a length stop: %q %d", finish, len(calls))
	}
}

func TestOpenAIReasoningEffortGating(t *testing.T) {
	cases := []struct {
		name   string
		model  models.Model
		effort string
		want   string
	}{
		{"grok-4 rejects the param", models.Model{Provider: models.ProviderXAI, APIModel: "grok-4-0709", CanReason: true}, "medium", ""},
		{"grok-4.1-fast rejects the param", models.Model{Provider: models.ProviderXAI, APIModel: "grok-4-1-fast-reasoning", CanReason: true}, "high", ""},
		{"grok-3-mini medium -> default", models.Model{Provider: models.ProviderXAI, APIModel: "grok-3-mini", CanReason: true}, "medium", "low"},
		{"grok-3-mini high", models.Model{Provider: models.ProviderXAI, APIModel: "grok-3-mini", CanReason: true}, "high", "high"},
		{"groq qwen3 default", models.Model{Provider: models.ProviderGROQ, APIModel: "qwen/qwen3-32b", CanReason: true}, "default", "default"},
		{"groq qwen3 high not accepted", models.Model{Provider: models.ProviderGROQ, APIModel: "qwen/qwen3-32b", CanReason: true}, "high", "default"},
		{"groq gpt-oss", models.Model{Provider: models.ProviderGROQ, APIModel: "openai/gpt-oss-120b", CanReason: true}, "low", "low"},
		{"groq deepseek distill", models.Model{Provider: models.ProviderGROQ, APIModel: "deepseek-r1-distill-llama-70b", CanReason: true}, "medium", ""},
		{"no effort chosen", models.Model{Provider: models.ProviderOpenRouter, APIModel: "openai/o4-mini", CanReason: true}, "", ""},
		{"openrouter effort", models.Model{Provider: models.ProviderOpenRouter, APIModel: "openai/o4-mini", CanReason: true, SupportsReasoningEffort: true}, "high", "high"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &openaiClient{providerOptions: providerClientOptions{model: tc.model, maxTokens: 100}, options: openaiOptions{reasoningEffort: clampOpenAIReasoningEffort(tc.effort)}}
			params := c.preparedParams(nil, nil)
			raw, _ := json.Marshal(params)
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			got, _ := body["reasoning_effort"].(string)
			if got != tc.want {
				t.Fatalf("reasoning_effort = %q, want %q (body %s)", got, tc.want, raw)
			}
			if _, ok := body["max_completion_tokens"]; !ok {
				t.Fatal("reasoning models keep max_completion_tokens")
			}
			if _, ok := body["think"]; ok {
				t.Fatal("the think extra field is gone")
			}
		})
	}
	if clampOpenAIReasoningEffort("") != "" || clampOpenAIReasoningEffort("bogus") != "" {
		t.Fatal("empty and unknown efforts must be omitted")
	}
}

func TestOpenRouterRequestShaping(t *testing.T) {
	model := models.Model{Provider: models.ProviderOpenRouter, APIModel: "anthropic/claude-sonnet-5"}
	c := &openaiClient{providerOptions: providerClientOptions{model: model, systemMessage: "sys", maxTokens: 100}}
	msgs := []message.Message{chatUser("first"), {Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "a"}}}, chatUser("second")}
	params := c.preparedParams(c.convertMessages(msgs), c.convertTools([]toolsPkg.BaseTool{}))
	raw, _ := json.Marshal(params)
	s := string(raw)
	if strings.Count(s, `"cache_control":{"type":"ephemeral"}`) != 2 {
		t.Fatalf("want 2 cache breakpoints (system + last user): %s", s)
	}
	var body struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Usage map[string]any `json:"usage"`
	}
	_ = json.Unmarshal(raw, &body)
	if !strings.Contains(string(body.Messages[3].Content), "cache_control") || strings.Contains(string(body.Messages[1].Content), "cache_control") {
		t.Fatalf("breakpoint must be on the last user message only: %s", s)
	}
	if body.Usage["include"] != true {
		t.Fatalf("usage.include missing: %s", s)
	}
	if strings.Contains(s, "require_parameters") {
		t.Fatal("require_parameters only with tools")
	}

	// Non-Anthropic/Google models on OpenRouter cache automatically.
	c.providerOptions.model.APIModel = "openai/gpt-5"
	raw, _ = json.Marshal(c.preparedParams(c.convertMessages(msgs), nil))
	if strings.Contains(string(raw), "cache_control") {
		t.Fatalf("no breakpoints for openai/*: %s", raw)
	}
}

func TestOpenRouterRequireParametersWithTools(t *testing.T) {
	c := &openaiClient{providerOptions: providerClientOptions{model: models.Model{Provider: models.ProviderOpenRouter, APIModel: "x/y"}, maxTokens: 100}}
	params := c.preparedParams(nil, c.convertTools([]toolsPkg.BaseTool{fakeTool{}}))
	raw, _ := json.Marshal(params)
	if !strings.Contains(string(raw), `"provider":{"require_parameters":true}`) {
		t.Fatalf("missing require_parameters: %s", raw)
	}
}

func TestOpenRouterReasoningDetailsRoundTrip(t *testing.T) {
	model := models.Model{Provider: models.ProviderOpenRouter, APIModel: "google/gemini-3-pro-preview"}
	d1 := `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"reasoning":"thin","reasoning_details":[{"type":"reasoning.text","text":"thin","index":0}]}}]}`
	d2 := `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"reasoning":"king","reasoning_details":[{"type":"reasoning.text","text":"king","signature":"sig==","index":0}]}}]}`
	d3 := `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"reasoning_details":[{"type":"reasoning.encrypted","data":"abc","index":1}],"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"ls","arguments":"{}"}}]}}]}`
	fin := `{"id":"c","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"cost":0.0042}}`
	cs := newChatServer(t, sseHandler(d1, d2, d3, fin, "[DONE]"))
	c := testOpenAIClient(t, cs.URL, model)
	_, resp, err := collectChat(c.streamChat(context.Background(), []message.Message{chatUser("hi")}, nil))
	if err != nil || resp == nil || len(resp.ToolCalls) != 1 {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	if resp.Usage.CostUSD != 0.0042 {
		t.Fatalf("cost = %v", resp.Usage.CostUSD)
	}
	details, ok := decodeReasoningDetails(resp.ToolCalls[0].ThoughtSignature, model.APIModel)
	if !ok {
		t.Fatalf("no reasoning details stored: %s", resp.ToolCalls[0].ThoughtSignature)
	}
	list := details.([]any)
	if len(list) != 2 {
		t.Fatalf("want 2 merged blocks, got %v", list)
	}
	first := list[0].(map[string]any)
	if first["text"] != "thinking" || first["signature"] != "sig==" {
		t.Fatalf("merge failed: %v", first)
	}

	// Replay: the next request carries reasoning_details unchanged.
	assistant := message.Message{Role: message.Assistant}
	assistant.AppendReasoningContent("thinking")
	assistant.SetToolCalls(resp.ToolCalls)
	out := c.convertMessages([]message.Message{chatUser("hi"), assistant})
	extras := out[2].OfAssistant.GetExtraFields()
	if _, ok := extras["reasoning_details"]; !ok {
		t.Fatalf("reasoning_details not replayed: %v", extras)
	}
	// Another model never receives them.
	c.providerOptions.model.APIModel = "anthropic/claude-sonnet-5"
	out = c.convertMessages([]message.Message{chatUser("hi"), assistant})
	if extras := out[2].OfAssistant.GetExtraFields(); extras["reasoning_details"] != nil || extras["reasoning"] != "thinking" {
		t.Fatalf("other model must get plain reasoning only: %v", extras)
	}
}

func TestReasoningReplayPerProvider(t *testing.T) {
	assistant := message.Message{Role: message.Assistant}
	assistant.AppendReasoningContent("r")
	assistant.AppendContent("a")
	cases := []struct {
		provider models.ModelProvider
		baseURL  string
		field    string
	}{
		{models.ProviderGROQ, "", ""},
		{models.ProviderXAI, "", ""},
		{models.ProviderOllama, "", ""},
		{models.ProviderOpenAI, "", ""},
		{models.ProviderOpenAI, "https://api.deepseek.com/v1", "reasoning_content"},
		{models.ProviderOpenAICompatible, "", "reasoning_content"},
		{models.ProviderLlamaCpp, "", "reasoning_content"},
		{models.ProviderOpenRouter, "", "reasoning"},
	}
	for _, tc := range cases {
		c := &openaiClient{providerOptions: providerClientOptions{model: models.Model{Provider: tc.provider}}, options: openaiOptions{baseURL: tc.baseURL}}
		extras := c.convertMessages([]message.Message{assistant})[0].OfAssistant.GetExtraFields()
		if tc.field == "" {
			if len(extras) != 0 {
				t.Errorf("%s: no replay expected, got %v", tc.provider, extras)
			}
			continue
		}
		if extras[tc.field] != "r" || len(extras) != 1 {
			t.Errorf("%s: want only %s, got %v", tc.provider, tc.field, extras)
		}
	}
}

func TestXAIConversationHeader(t *testing.T) {
	cs := newChatServer(t, sseHandler(contentChunk("ok"), doneChunk, "[DONE]"))
	c := testOpenAIClient(t, cs.URL, models.Model{Provider: models.ProviderXAI, APIModel: "grok-4"})
	ctx := context.WithValue(context.Background(), toolsPkg.SessionIDContextKey, "sess-1")
	if _, _, err := collectChat(c.streamChat(ctx, []message.Message{chatUser("hi")}, nil)); err != nil {
		t.Fatal(err)
	}
	if got := cs.headers[0].Get("x-grok-conv-id"); got != "sess-1" {
		t.Fatalf("x-grok-conv-id = %q", got)
	}
}

func TestThinkTagParsingEnabledForLocalGateways(t *testing.T) {
	setTestConfig(t)
	for _, p := range []models.ModelProvider{models.ProviderLlamaCpp, models.ProviderLocal, models.ProviderOpenAICompatible, models.ProviderOllama} {
		prov, err := NewProvider(p, WithModel(models.Model{Provider: p, APIModel: "m"}), WithOpenAIOptions(WithOpenAIBaseURL("http://127.0.0.1:1/v1")))
		if err != nil {
			t.Fatal(err)
		}
		for unwrapped := false; !unwrapped; {
			switch w := prov.(type) {
			case *instrumentedProvider:
				prov = w.inner
			case *compactProfileProvider:
				prov = w.inner
			case *ollamaRuntimeProvider:
				prov = w.inner
			default:
				unwrapped = true
			}
		}
		inner := prov.(*baseProvider[OpenAIClient]).client.(*openaiClient)
		if !inner.options.parseThinkTags {
			t.Errorf("%s: think tag parsing not enabled", p)
		}
	}
}
