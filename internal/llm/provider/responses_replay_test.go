package provider

import (
	"context"
	"encoding/json"
	"errors"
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
)

// ---- OpenAI Responses: persisted reasoning ----

func TestOpenAIResponsesReasoningPersistedWithToolCallAndReplayedFromHistory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, toolTurnCompleted)
	}))
	defer srv.Close()
	m := gpt5Model()
	m.APIModel = "gpt-5-persist"
	o := newTestOpenAIClient(t, srv.URL, m)
	user := message.Message{Role: message.User, SessionID: "sess-persist", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}
	_, _, final, err := collect(t, o.stream(context.Background(), []message.Message{user}, []tools.BaseTool{fakeTool{}}))
	if err != nil {
		t.Fatal(err)
	}
	sig := final.ToolCalls[0].ThoughtSignature
	p, ok := decodeResponsesReasoning(sig)
	if !ok || p.Model != "gpt-5-persist" || len(p.Items) != 1 || p.FCIDs["call_1"] != "fc_1" {
		t.Fatalf("payload not persisted on the tool call: %s", sig)
	}
	if _, isAnthropic := decodeThinkingPayload(sig); isAnthropic {
		t.Fatal("payload must not be mistaken for Anthropic thinking")
	}

	// Simulate a restart / another process: the in-memory store is empty.
	openaiReasoningStore.drop(rsStoreKey("sess-persist", "gpt-5-persist"))
	assistant := message.Message{Role: message.Assistant, SessionID: "sess-persist", Parts: []message.ContentPart{final.ToolCalls[0]}}
	toolMsg := message.Message{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "call_1", Content: "a"}}}
	items := o.convertMessagesToResponses([]message.Message{user, assistant, toolMsg}, rsStoreKey("sess-persist", "gpt-5-persist"))
	raw, _ := json.Marshal(items)
	if !strings.Contains(string(raw), `"encrypted_content":"ENC"`) || !strings.Contains(string(raw), `"id":"fc_1"`) {
		t.Fatalf("reasoning not replayed from history: %s", raw)
	}

	// Another model never gets this payload.
	other := newTestOpenAIClient(t, srv.URL, gpt5Model())
	raw2, _ := json.Marshal(other.convertMessagesToResponses([]message.Message{user, assistant, toolMsg}, rsStoreKey("sess-persist", "gpt-5")))
	if strings.Contains(string(raw2), "ENC") {
		t.Fatalf("reasoning replayed to another model: %s", raw2)
	}
	// Replay off (after a rejection) sends nothing either.
	raw3, _ := json.Marshal(o.convertMessagesToResponsesReplay([]message.Message{user, assistant, toolMsg}, rsStoreKey("sess-persist", "gpt-5-persist"), false))
	if strings.Contains(string(raw3), "ENC") {
		t.Fatalf("reasoning replayed with replay off: %s", raw3)
	}
}

func TestOpenAIResponsesPromptCacheRetention(t *testing.T) {
	user := message.Message{Role: message.User, SessionID: "s", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}
	cases := []struct {
		model, baseURL string
		provider       models.ModelProvider
		want           bool
	}{
		{"gpt-5.1", "", models.ProviderOpenAI, true},
		{"gpt-4.1-2025-04-14", "https://api.openai.com/v1", models.ProviderOpenAI, true},
		{"gpt-5.6", "", models.ProviderOpenAI, false},
		{"gpt-5-mini", "", models.ProviderOpenAI, false},
		{"gpt-5.1", "https://res.openai.azure.com/openai/v1/", models.ProviderAzure, false},
	}
	for _, tc := range cases {
		m := gpt5Model()
		m.APIModel, m.Provider = tc.model, tc.provider
		o := newTestOpenAIClient(t, "http://unused", m)
		o.options.baseURL = tc.baseURL
		body, err := o.buildResponsesBody([]message.Message{user}, nil, newRSFeatures())
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Contains(string(body), `"prompt_cache_retention":"24h"`)
		if got != tc.want {
			t.Errorf("%s @ %q: retention=%v want %v", tc.model, tc.baseURL, got, tc.want)
		}
	}

	// A 400 naming the field drops it for the retry.
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(raw))
		if len(bodies) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"Unknown parameter: 'prompt_cache_retention'.","type":"invalid_request_error"}}`)
			return
		}
		sse(w, `{"type":"response.completed","response":{"status":"completed","output":[]}}`)
	}))
	defer srv.Close()
	m := gpt5Model()
	m.APIModel = "gpt-5.1"
	o := newTestOpenAIClient(t, srv.URL, m)
	o.options.baseURL = ""
	if _, err := o.send(context.Background(), []message.Message{user}, nil); err != nil {
		t.Fatal(err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], "prompt_cache_retention") || strings.Contains(bodies[1], "prompt_cache_retention") {
		t.Fatalf("retention not dropped after rejection: %d requests", len(bodies))
	}
}

// ---- Azure ----

func TestResolveAzureEndpoint(t *testing.T) {
	cases := []struct {
		configured, env, version string
		wantURL                  string
		legacy, err              bool
	}{
		{"https://res.openai.azure.com", "", "", "https://res.openai.azure.com/openai/v1/", false, false},
		{"https://res.openai.azure.com/openai/v1", "", "2025-04-01-preview", "https://res.openai.azure.com/openai/v1/", false, false},
		{"https://res.services.ai.azure.com/openai/", "", "", "https://res.services.ai.azure.com/openai/v1/", false, false},
		{"", "https://res.openai.azure.com", "2025-04-01-preview", "https://res.openai.azure.com", true, false},
		{"https://res.openai.azure.com/?api-version=2024-10-21", "", "", "https://res.openai.azure.com", true, false},
		{"", "", "2025-04-01-preview", "", false, true},
	}
	for _, tc := range cases {
		ep, err := resolveAzureEndpoint(tc.configured, tc.env, tc.version)
		if tc.err {
			if err == nil {
				t.Errorf("%+v: want error", tc)
			}
			continue
		}
		if err != nil || ep.baseURL != tc.wantURL || ep.legacy != tc.legacy {
			t.Errorf("%+v: got %+v err=%v", tc, ep, err)
		}
	}
}

func TestAzureNoEndpointNeverFallsBackToOpenAI(t *testing.T) {
	setProviderConfigForTests(t)
	t.Setenv("AZURE_OPENAI_ENDPOINT", "")
	t.Setenv("AZURE_OPENAI_API_VERSION", "")
	c := newAzureClient(providerClientOptions{apiKey: "azure-secret", model: models.AzureModels[models.AzureGPT41]}).(*azureClient)
	if _, err := c.send(context.Background(), nil, nil); !errors.Is(err, errAzureNoEndpoint) {
		t.Fatalf("send err = %v, want errAzureNoEndpoint", err)
	}
	var streamErr error
	for ev := range c.stream(context.Background(), nil, nil) {
		streamErr = ev.Error
	}
	if !errors.Is(streamErr, errAzureNoEndpoint) {
		t.Fatalf("stream err = %v", streamErr)
	}
}

func TestAzureV1EndpointAuthAndRouting(t *testing.T) {
	setProviderConfigForTests(t)
	t.Setenv("OPENAI_API_KEY", "openai-secret-must-not-leak")
	t.Setenv("AZURE_OPENAI_API_VERSION", "")
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		if r.Header.Get("Api-Key") != "azure-secret" || r.Header.Get("Authorization") != "" {
			t.Errorf("bad auth headers: api-key=%q authorization=%q", r.Header.Get("Api-Key"), r.Header.Get("Authorization"))
		}
		if r.URL.Query().Get("api-version") != "" {
			t.Errorf("v1 must not send api-version")
		}
		if r.Header.Get("X-Extra") != "1" {
			t.Errorf("account extra header missing")
		}
		if strings.HasSuffix(r.URL.Path, "/responses") {
			sse(w, `{"type":"response.output_text.delta","delta":"ok"}`,
				`{"type":"response.completed","response":{"status":"completed","output":[]}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c","object":"chat.completion","created":1,"model":"gpt-4.1","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}))
	defer srv.Close()

	user := []message.Message{{Role: message.User, SessionID: "az", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	for _, tc := range []struct {
		model    models.Model
		wantPath string
	}{
		{models.AzureModels[models.AzureGPT41], "/openai/v1/chat/completions"},
		{models.AzureModels[models.AzureGPT51Codex], "/openai/v1/responses"},
	} {
		c := newAzureClient(providerClientOptions{
			apiKey: "azure-secret", model: tc.model, maxTokens: 100,
			openaiOptions: []OpenAIOption{WithOpenAIBaseURL(srv.URL), WithOpenAIExtraHeaders(map[string]string{"X-Extra": "1"})},
		}).(*azureClient)
		resp, err := c.send(context.Background(), user, nil)
		if err != nil || resp.Content != "ok" {
			t.Fatalf("%s: resp=%+v err=%v", tc.model.APIModel, resp, err)
		}
		mu.Lock()
		last := paths[len(paths)-1]
		mu.Unlock()
		if last != tc.wantPath {
			t.Fatalf("%s: path %s, want %s", tc.model.APIModel, last, tc.wantPath)
		}
	}
}

// ---- Copilot Responses: stateless reasoning replay ----

func TestCopilotResponsesStatelessReasoningReplay(t *testing.T) {
	setProviderConfigForTests(t)
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"resp_1","object":"response","created_at":1,"model":"gpt-6-sol","status":"completed",
			"output":[{"type":"reasoning","id":"rs_9","encrypted_content":"ENC9","summary":[]},
			{"type":"function_call","id":"fc_9","call_id":"call_9","name":"ls","arguments":"{}","status":"completed"}],
			"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":1},"total_tokens":15}}`)
	}))
	defer srv.Close()

	c := newTestCopilotClient(t, srv.URL, reasoningCapableModel(), "high")
	user := message.Message{Role: message.User, SessionID: "cp-1", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}
	resp, err := c.sendWithResponsesAPI(context.Background(), []message.Message{user}, []tools.BaseTool{fakeTool{}})
	if err != nil {
		t.Fatal(err)
	}
	b := bodies[0]
	if b["store"] != false {
		t.Fatalf("store must be false: %v", b["store"])
	}
	if inc, _ := b["include"].([]any); len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Fatalf("bad include: %v", b["include"])
	}
	if len(resp.ToolCalls) != 1 {
		t.Fatalf("tool calls: %+v", resp.ToolCalls)
	}
	if _, ok := decodeResponsesReasoning(resp.ToolCalls[0].ThoughtSignature); !ok {
		t.Fatal("reasoning not persisted on the Copilot tool call")
	}

	// Next turn from persisted history only (store emptied).
	openaiReasoningStore.drop(rsStoreKey("cp-1", "gpt-6-sol"))
	assistant := message.Message{Role: message.Assistant, ID: "m-1", SessionID: "cp-1", Parts: []message.ContentPart{
		message.TextContent{Text: "checking"}, resp.ToolCalls[0]}}
	toolMsg := message.Message{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "call_9", Content: "a"}}}
	history := []message.Message{user, assistant, toolMsg}
	if _, err := c.sendWithResponsesAPI(context.Background(), history, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.sendWithResponsesAPI(context.Background(), history, nil); err != nil {
		t.Fatal(err)
	}
	in1, _ := json.Marshal(bodies[1]["input"])
	in2, _ := json.Marshal(bodies[2]["input"])
	if !strings.Contains(string(in1), `"encrypted_content":"ENC9"`) || !strings.Contains(string(in1), `"id":"fc_9"`) {
		t.Fatalf("reasoning not replayed: %s", in1)
	}
	if string(in1) != string(in2) {
		t.Fatalf("input must be deterministic between requests:\n%s\n%s", in1, in2)
	}
}

func TestCopilotResponsesReplayRejectionRetriesWithoutReplay(t *testing.T) {
	setProviderConfigForTests(t)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"The encrypted content for item rs_9 could not be verified.","code":"invalid_encrypted_content"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"r","object":"response","created_at":1,"model":"gpt-6-sol","status":"completed",
			"output":[{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}],
			"usage":{"input_tokens":1,"input_tokens_details":{"cached_tokens":0},"output_tokens":1,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":2}}`)
	}))
	defer srv.Close()
	c := newTestCopilotClient(t, srv.URL, reasoningCapableModel(), "high")
	payload := encodeResponsesReasoning("gpt-6-sol", &rsTurnState{reasoning: []json.RawMessage{json.RawMessage(`{"type":"reasoning","id":"rs_9","encrypted_content":"BAD","summary":[]}`)}})
	history := []message.Message{
		{Role: message.User, SessionID: "cp-2", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}},
		{Role: message.Assistant, SessionID: "cp-2", Parts: []message.ContentPart{message.ToolCall{ID: "call_9", Name: "ls", Input: "{}", Finished: true, ThoughtSignature: payload}}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "call_9", Content: "a"}}},
	}
	resp, err := c.sendWithResponsesAPI(context.Background(), history, nil)
	if err != nil || resp.Content != "ok" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[0], "BAD") || strings.Contains(bodies[1], "BAD") {
		t.Fatalf("expected one replay attempt then a plain retry, got %d bodies", len(bodies))
	}
}

// ---- Copilot Messages endpoint ----

func copilotClaudeModel() models.Model {
	return models.Model{
		ID: "copilot.claude-sonnet-4.5", APIModel: "claude-sonnet-4.5", Provider: models.ProviderCopilot,
		ContextWindow: 200_000, DefaultMaxTokens: 4096,
		SupportedEndpoints: []string{models.CopilotEndpointChatCompletions, models.CopilotEndpointMessages},
	}
}

func TestCopilotMessagesEndpointRouting(t *testing.T) {
	setProviderConfigForTests(t)
	t.Setenv("ANTHROPIC_API_KEY", "anthropic-secret-must-not-leak")
	t.Setenv("PANDO_COPILOT_MESSAGES_ENDPOINT", "")
	var gotPath, gotAuth, gotKey, gotBeta, gotIntegration string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotKey = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Api-Key")
		gotBeta, gotIntegration = r.Header.Get("Anthropic-Beta"), r.Header.Get("Copilot-Integration-Id")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4.5","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}}`)
	}))
	defer srv.Close()

	c := newTestCopilotClient(t, srv.URL, copilotClaudeModel(), "medium")
	if c.useMessagesAPI() {
		t.Fatal("the Messages route must be opt-in")
	}
	enabled := true
	c.options.messagesEndpoint = &enabled
	if !c.useMessagesAPI() {
		t.Fatal("enabled Messages route not used for a model advertising /v1/messages")
	}
	noRoute := newTestCopilotClient(t, srv.URL, models.Model{APIModel: "claude-sonnet-4", Provider: models.ProviderCopilot}, "medium")
	noRoute.options.messagesEndpoint = &enabled
	if noRoute.useMessagesAPI() {
		t.Fatal("models without /v1/messages metadata must keep /chat/completions")
	}

	msgs := []message.Message{{Role: message.User, SessionID: "cm", Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	resp, err := c.send(context.Background(), msgs, nil)
	if err != nil || resp.Content != "hello" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	if gotPath != "/v1/messages" {
		t.Fatalf("path %s", gotPath)
	}
	if gotAuth != "Bearer test-bearer-token" || gotKey != "" {
		t.Fatalf("auth=%q x-api-key=%q", gotAuth, gotKey)
	}
	if gotBeta != copilotMessagesBeta || gotIntegration == "" {
		t.Fatalf("beta=%q integration=%q", gotBeta, gotIntegration)
	}
	if gotBody["model"] != "claude-sonnet-4.5" {
		t.Fatalf("model %v", gotBody["model"])
	}
	if !strings.Contains(fmt.Sprint(gotBody["system"]), "cache_control") {
		t.Fatalf("system prompt should carry a cache breakpoint: %v", gotBody["system"])
	}
	// The Anthropic client is reused between requests of the same model.
	if c.messagesClient() != c.messagesClient() {
		t.Fatal("messages client not cached")
	}
}
