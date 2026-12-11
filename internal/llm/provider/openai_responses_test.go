package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		var t struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(e), &t)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", t.Type, e)
	}
}

func gpt5Model() models.Model {
	return models.Model{ID: "openai.gpt-5", APIModel: "gpt-5", Provider: models.ProviderOpenAI, CanReason: true, SupportsReasoningEffort: true, DefaultMaxTokens: 4096}
}

func newTestOpenAIClient(t *testing.T, baseURL string, model models.Model) *openaiClient {
	t.Helper()
	setProviderConfigForTests(t)
	return &openaiClient{
		providerOptions:   providerClientOptions{model: model, maxTokens: 2048, systemMessage: "sys prompt"},
		options:           openaiOptions{baseURL: baseURL, reasoningEffort: "high"},
		client:            openai.NewClient(option.WithBaseURL(baseURL), option.WithAPIKey("k")),
		responsesEligible: true,
	}
}

type fakeTool struct{}

func (fakeTool) Info() tools.ToolInfo {
	return tools.ToolInfo{Name: "ls", Description: "list", Parameters: map[string]any{"path": map[string]any{"type": "string"}}, Required: []string{"path"}}
}

func (fakeTool) Run(ctx context.Context, params tools.ToolCall) (tools.ToolResponse, error) {
	return tools.ToolResponse{}, nil
}

func collect(t *testing.T, ch <-chan ProviderEvent) (content, thinking string, final *ProviderResponse, err error) {
	t.Helper()
	for ev := range ch {
		switch ev.Type {
		case EventContentDelta:
			content += ev.Content
		case EventThinkingDelta:
			thinking += ev.Thinking
		case EventComplete:
			final = ev.Response
		case EventError:
			err = ev.Error
		}
	}
	return
}

const toolTurnCompleted = `{"type":"response.completed","response":{"status":"completed","output":[` +
	`{"type":"reasoning","id":"rs_1","status":"completed","encrypted_content":"ENC","summary":[{"type":"summary_text","text":"thinking"}]},` +
	`{"type":"function_call","id":"fc_1","call_id":"call_1","name":"ls","arguments":"{\"path\":\".\"}","status":"completed"}],` +
	`"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":40},"output_tokens_details":{"reasoning_tokens":7}}}}`

func TestOpenAIResponsesStreamAndReasoningReplay(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		bodies = append(bodies, b)
		n := len(bodies)
		mu.Unlock()
		if n == 1 {
			sse(w,
				`{"type":"response.reasoning_summary_part.added"}`,
				`{"type":"response.reasoning_summary_text.delta","delta":"think "}`,
				`{"type":"response.reasoning_summary_part.added"}`,
				`{"type":"response.reasoning_summary_text.delta","delta":"more"}`,
				`{"type":"response.output_text.delta","delta":"Hello"}`,
				`{"type":"response.output_text.delta","delta":" world"}`,
				toolTurnCompleted)
			return
		}
		sse(w, `{"type":"response.output_text.delta","delta":"done"}`,
			`{"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":1}}}`)
	}))
	defer srv.Close()

	o := newTestOpenAIClient(t, srv.URL, gpt5Model())
	user := message.Message{Role: message.User, SessionID: "sess-1", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}

	content, thinking, final, err := collect(t, o.stream(context.Background(), []message.Message{user}, []tools.BaseTool{fakeTool{}}))
	if err != nil {
		t.Fatal(err)
	}
	if content != "Hello world" || thinking != "think \n\nmore" {
		t.Fatalf("content=%q thinking=%q", content, thinking)
	}
	if final.FinishReason != message.FinishReasonToolUse || len(final.ToolCalls) != 1 || final.ToolCalls[0].ID != "call_1" || final.ToolCalls[0].Input != `{"path":"."}` {
		t.Fatalf("bad final: %+v", final)
	}
	if final.Usage.InputTokens != 60 || final.Usage.CacheReadTokens != 40 || final.Usage.OutputTokens != 20 || final.Usage.ReasoningTokens != 7 {
		t.Fatalf("bad usage: %+v", final.Usage)
	}

	// Request body shape.
	b := bodies[0]
	if b["model"] != "gpt-5" || b["store"] != false || b["stream"] != true || b["instructions"] != "sys prompt" || b["parallel_tool_calls"] != true || b["prompt_cache_key"] != "sess-1" {
		t.Fatalf("bad body: %v", b)
	}
	if r := b["reasoning"].(map[string]any); r["effort"] != "high" || r["summary"] != "auto" {
		t.Fatalf("bad reasoning: %v", r)
	}
	if inc := b["include"].([]any); len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Fatalf("bad include: %v", inc)
	}
	if tx := b["text"].(map[string]any); tx["verbosity"] != "low" {
		t.Fatalf("bad text: %v", tx)
	}
	tl := b["tools"].([]any)[0].(map[string]any)
	if tl["type"] != "function" || tl["name"] != "ls" {
		t.Fatalf("bad tool: %v", tl)
	}

	// Second turn: replay reasoning before the function_call, with ids.
	assistant := message.Message{Role: message.Assistant, SessionID: "sess-1", Parts: []message.ContentPart{
		message.TextContent{Text: "Hello world"},
		message.ToolCall{ID: "call_1", Name: "ls", Input: `{"path":"."}`, Finished: true},
	}}
	toolMsg := message.Message{Role: message.Tool, SessionID: "sess-1", Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "call_1", Name: "ls", Content: "a.txt"},
	}}
	_, _, final2, err := collect(t, o.stream(context.Background(), []message.Message{user, assistant, toolMsg}, nil))
	if err != nil || final2.Content != "done" || final2.FinishReason != message.FinishReasonEndTurn {
		t.Fatalf("turn 2: %v %+v", err, final2)
	}
	input := bodies[1]["input"].([]any)
	var types []string
	for _, it := range input {
		m := it.(map[string]any)
		ty := m["type"].(string)
		types = append(types, ty)
		switch ty {
		case "reasoning":
			if m["id"] != "rs_1" || m["encrypted_content"] != "ENC" {
				t.Fatalf("bad replayed reasoning: %v", m)
			}
		case "function_call":
			if m["id"] != "fc_1" || m["call_id"] != "call_1" {
				t.Fatalf("bad function_call: %v", m)
			}
		case "function_call_output":
			if m["output"] != "a.txt" {
				t.Fatalf("bad output: %v", m)
			}
		}
	}
	if got := strings.Join(types, ","); got != "message,reasoning,message,function_call,function_call_output" {
		t.Fatalf("input order: %s", got)
	}
	if _, ok := bodies[1]["tools"]; ok {
		t.Fatal("tools must be omitted when none are given")
	}
}

func TestOpenAIResponsesNoReplayAcrossModelsOrWithoutState(t *testing.T) {
	setProviderConfigForTests(t)
	o := newTestOpenAIClient(t, "http://unused", gpt5Model())
	assistant := message.Message{Role: message.Assistant, SessionID: "other", Parts: []message.ContentPart{
		message.ToolCall{ID: "call_x", Name: "ls", Input: `{}`, Finished: true}}}
	toolMsg := message.Message{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "call_x", Content: "ok"}}}
	items := o.convertMessagesToResponses([]message.Message{assistant, toolMsg}, rsStoreKey("other", "gpt-5"))
	first := items[0].(map[string]any)
	if first["type"] != "function_call" {
		t.Fatalf("unexpected first item: %v", first)
	}
	if _, ok := first["id"]; ok {
		t.Fatal("function_call id must be omitted without its reasoning item")
	}
}

func TestOpenAIResponsesIncompleteMaxTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"type":"response.output_text.delta","delta":"cut"}`,
			`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`)
	}))
	defer srv.Close()
	o := newTestOpenAIClient(t, srv.URL, gpt5Model())
	resp, err := o.send(context.Background(), []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "x"}}}}, nil)
	if err != nil || resp.FinishReason != message.FinishReasonMaxTokens || resp.Content != "cut" {
		t.Fatalf("%v %+v", err, resp)
	}
}

func TestOpenAIResponsesDropsRejectedOptionalFields(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		if calls == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"Unsupported parameter: reasoning.summary","type":"invalid_request_error"}}`)
			return
		}
		if r := b["reasoning"].(map[string]any); r["summary"] != nil {
			t.Errorf("summary must be dropped on retry: %v", r)
		}
		sse(w, `{"type":"response.completed","response":{"status":"completed","output":[]}}`)
	}))
	defer srv.Close()
	o := newTestOpenAIClient(t, srv.URL, gpt5Model())
	if _, err := o.send(context.Background(), []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "x"}}}}, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls=%d", calls)
	}
}

func TestOpenAIResponsesFallbackToChatCompletions(t *testing.T) {
	var responsesHits, chatHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/responses":
			responsesHits++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"message":"Not Found","type":"invalid_request_error"}}`)
		case "/chat/completions":
			chatHits++
			raw, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(raw), `"stream":true`) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi chat"}}]}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"hi chat"},"finish_reason":null}]}`+"\n\n")
			io.WriteString(w, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\n")
			io.WriteString(w, "data: [DONE]\n\n")
		}
	}))
	defer srv.Close()
	m := gpt5Model()
	m.APIModel = "gpt-5-fallback-test"
	o := newTestOpenAIClient(t, srv.URL, m)
	defer responsesUnsupported.Delete(o.unsupportedKey())
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "x"}}}}

	content, _, final, err := collect(t, o.stream(context.Background(), msgs, nil))
	if err != nil || content != "hi chat" || final == nil || final.FinishReason != message.FinishReasonEndTurn {
		t.Fatalf("%v %q %+v", err, content, final)
	}
	if _, err := o.send(context.Background(), msgs, nil); err != nil {
		t.Fatal(err)
	}
	if responsesHits != 1 || chatHits != 2 {
		t.Fatalf("responses=%d chat=%d (fallback must be remembered)", responsesHits, chatHits)
	}
}

func TestOpenAIResponsesEligibility(t *testing.T) {
	yes := true
	no := false
	cases := []struct {
		name string
		opts providerClientOptions
		oo   openaiOptions
		want bool
	}{
		{"native gpt-5", providerClientOptions{model: gpt5Model()}, openaiOptions{}, true},
		{"native explicit url", providerClientOptions{model: gpt5Model()}, openaiOptions{baseURL: "https://api.openai.com/v1"}, true},
		{"gpt-4o stays on chat", providerClientOptions{model: models.Model{Provider: models.ProviderOpenAI, APIModel: "gpt-4o"}}, openaiOptions{}, false},
		{"custom base url", providerClientOptions{model: gpt5Model()}, openaiOptions{baseURL: "http://localhost:8080/v1"}, false},
		{"compatible provider", providerClientOptions{model: models.Model{Provider: models.ProviderOpenAICompatible, APIModel: "gpt-5"}}, openaiOptions{}, false},
		{"forced on compatible", providerClientOptions{model: models.Model{Provider: models.ProviderOpenAICompatible, APIModel: "x"}}, openaiOptions{responsesAPI: &yes}, true},
		{"forced off", providerClientOptions{model: gpt5Model()}, openaiOptions{responsesAPI: &no}, false},
		{"think tags", providerClientOptions{model: gpt5Model()}, openaiOptions{parseThinkTags: true}, false},
	}
	for _, c := range cases {
		if got := openaiResponsesEligible(c.opts, c.oo); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestOpenAIResponsesVerbosityOptions(t *testing.T) {
	o := &openaiClient{providerOptions: providerClientOptions{model: gpt5Model()}}
	if v := o.responsesVerbosity(); v != "low" {
		t.Fatalf("default verbosity %q", v)
	}
	o.options.verbosity = "high"
	if v := o.responsesVerbosity(); v != "high" {
		t.Fatalf("got %q", v)
	}
	o.options.verbosity = "off"
	if v := o.responsesVerbosity(); v != "" {
		t.Fatalf("got %q", v)
	}
	o.providerOptions.model.APIModel = "o3"
	o.options.verbosity = ""
	if v := o.responsesVerbosity(); v != "" {
		t.Fatalf("o3 must not send verbosity, got %q", v)
	}
}

func TestOpenAIResponsesGenericBadRequestKeepsAPIEnabled(t *testing.T) {
	var responsesHits, chatHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses" {
			responsesHits++
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"Unsupported parameter: 'foo' is not supported with this tool","type":"invalid_request_error"}}`)
			return
		}
		chatHits++
	}))
	defer srv.Close()
	m := gpt5Model()
	m.APIModel = "gpt-5-generic-400"
	o := newTestOpenAIClient(t, srv.URL, m)
	defer responsesUnsupported.Delete(o.unsupportedKey())
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "x"}}}}
	if _, err := o.send(context.Background(), msgs, nil); err == nil {
		t.Fatal("generic 400 must be returned as an error")
	}
	if _, off := responsesUnsupported.Load(o.unsupportedKey()); off {
		t.Fatal("a generic 400 must not disable the Responses API for the process")
	}
	if !o.useResponses() || chatHits != 0 {
		t.Fatalf("useResponses=%v chatHits=%d", o.useResponses(), chatHits)
	}
}

func TestOpenAIResponsesBadRequestNamingEndpointFallsBack(t *testing.T) {
	var chatHits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/responses" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"The Responses API is not supported for this model.","type":"invalid_request_error"}}`)
			return
		}
		chatHits++
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi chat"}}]}`)
	}))
	defer srv.Close()
	m := gpt5Model()
	m.APIModel = "gpt-5-named-400"
	o := newTestOpenAIClient(t, srv.URL, m)
	defer responsesUnsupported.Delete(o.unsupportedKey())
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "x"}}}}
	if _, _, _, err := collect(t, o.stream(context.Background(), msgs, nil)); err != nil {
		t.Fatal(err)
	}
	if chatHits == 0 || o.useResponses() {
		t.Fatalf("expected chat fallback and flag; chatHits=%d useResponses=%v", chatHits, o.useResponses())
	}
}

func TestOpenAIResponsesItemNotFoundDropsReasoningAndRetries(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		n := len(bodies)
		mu.Unlock()
		switch n {
		case 1:
			sse(w, toolTurnCompleted)
		case 2:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"message":"Item with id 'rs_1' not found. Items are not persisted when store is set to false.","type":"invalid_request_error"}}`)
		default:
			sse(w, `{"type":"response.output_text.delta","delta":"ok"}`,
				`{"type":"response.completed","response":{"status":"completed","output":[]}}`)
		}
	}))
	defer srv.Close()
	m := gpt5Model()
	m.APIModel = "gpt-5-item-nf"
	o := newTestOpenAIClient(t, srv.URL, m)
	defer responsesUnsupported.Delete(o.unsupportedKey())
	user := message.Message{Role: message.User, SessionID: "sess-nf", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}
	if _, _, _, err := collect(t, o.stream(context.Background(), []message.Message{user}, []tools.BaseTool{fakeTool{}})); err != nil {
		t.Fatal(err)
	}
	assistant := message.Message{Role: message.Assistant, SessionID: "sess-nf", Parts: []message.ContentPart{
		message.ToolCall{ID: "call_1", Name: "ls", Input: `{"path":"."}`, Finished: true}}}
	toolMsg := message.Message{Role: message.Tool, SessionID: "sess-nf", Parts: []message.ContentPart{
		message.ToolResult{ToolCallID: "call_1", Name: "ls", Content: "a.txt"}}}
	content, _, _, err := collect(t, o.stream(context.Background(), []message.Message{user, assistant, toolMsg}, nil))
	if err != nil || content != "ok" {
		t.Fatalf("content=%q err=%v", content, err)
	}
	if len(bodies) != 3 {
		t.Fatalf("requests = %d, want 3 (initial, stale replay, retry)", len(bodies))
	}
	if !strings.Contains(bodies[1], `"rs_1"`) {
		t.Fatal("second request should have replayed the stored reasoning")
	}
	if strings.Contains(bodies[2], `"rs_1"`) || strings.Contains(bodies[2], `"fc_1"`) {
		t.Fatalf("retry must not replay stored items: %s", bodies[2])
	}
	if !o.useResponses() {
		t.Fatal("item-not-found must not disable the Responses API")
	}
}
