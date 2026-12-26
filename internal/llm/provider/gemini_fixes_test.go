package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"google.golang.org/genai"
)

func TestGeminiUsageDoesNotDoubleCountCacheAndBillsThoughts(t *testing.T) {
	got := geminiUsage(&genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:        10_000,
		CachedContentTokenCount: 8_000,
		CandidatesTokenCount:    300,
		ThoughtsTokenCount:      700,
	})
	want := TokenUsage{InputTokens: 2_000, CacheReadTokens: 8_000, OutputTokens: 1_000, ReasoningTokens: 700}
	if got != want {
		t.Fatalf("geminiUsage = %+v, want %+v", got, want)
	}
	// The context counter (input + cache read) equals the real prompt size.
	if got.InputTokens+got.CacheReadTokens != 10_000 {
		t.Fatalf("context = %d, want 10000", got.InputTokens+got.CacheReadTokens)
	}
	if (geminiUsage(nil) != TokenUsage{}) {
		t.Fatal("nil usage must be zero")
	}
}

func geminiTestClient(maxRetries int) *geminiClient {
	return &geminiClient{providerOptions: providerClientOptions{maxRetries: maxRetries}}
}

func TestGeminiShouldRetryClassifiesAPIErrors(t *testing.T) {
	g := geminiTestClient(3)
	retryInfo := func(delay string) []map[string]any {
		return []map[string]any{{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": delay}}
	}
	tests := []struct {
		name      string
		err       error
		wantRetry bool
		wantAfter int64 // 0 = do not check
	}{
		{"429 resource exhausted text", genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Message: "Resource has been exhausted (e.g. check quota)."}, true, 0},
		{"503 unavailable", genai.APIError{Code: 503, Status: "UNAVAILABLE", Message: "The model is overloaded."}, true, 0},
		{"500 internal", genai.APIError{Code: 500, Status: "INTERNAL"}, true, 0},
		{"504 deadline", genai.APIError{Code: 504, Status: "DEADLINE_EXCEEDED"}, true, 0},
		{"wrapped 429", fmt.Errorf("wrap: %w", genai.APIError{Code: 429}), true, 0},
		{"400 invalid argument", genai.APIError{Code: 400, Status: "INVALID_ARGUMENT"}, false, 0},
		{"403 permission", genai.APIError{Code: 403, Status: "PERMISSION_DENIED"}, false, 0},
		{"retry info honoured", genai.APIError{Code: 429, Details: retryInfo("7s")}, true, 7_000},
		{"retry info capped", genai.APIError{Code: 429, Details: retryInfo("120s")}, true, 60_000},
		{"daily quota not retried", genai.APIError{Code: 429, Details: retryInfo("3600s")}, false, 0},
		{"context canceled", context.Canceled, false, 0},
		{"transport text fallback", fmt.Errorf("read tcp: connection reset by peer"), true, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			retry, after, err := g.shouldRetry(1, tc.err)
			if retry != tc.wantRetry {
				t.Fatalf("retry = %v (err %v), want %v", retry, err, tc.wantRetry)
			}
			if !retry && err == nil {
				t.Fatal("no retry must return an error")
			}
			if tc.wantAfter != 0 && after != tc.wantAfter {
				t.Fatalf("after = %d, want %d", after, tc.wantAfter)
			}
		})
	}
	if retry, _, err := g.shouldRetry(4, genai.APIError{Code: 503}); retry || err == nil || !strings.Contains(err.Error(), "maximum retry") {
		t.Fatalf("over the limit: retry=%v err=%v", retry, err)
	}
}

func TestGeminiFinishReasonMapping(t *testing.T) {
	tests := []struct {
		reason      genai.FinishReason
		want        message.FinishReason
		wantDetails bool
	}{
		{genai.FinishReasonStop, message.FinishReasonEndTurn, false},
		{genai.FinishReasonMaxTokens, message.FinishReasonMaxTokens, false},
		{genai.FinishReasonSafety, message.FinishReasonRefusal, true},
		{genai.FinishReasonRecitation, message.FinishReasonRefusal, true},
		{genai.FinishReasonProhibitedContent, message.FinishReasonRefusal, true},
		{genai.FinishReasonBlocklist, message.FinishReasonRefusal, true},
		{genai.FinishReasonSPII, message.FinishReasonRefusal, true},
		{genai.FinishReasonMalformedFunctionCall, message.FinishReasonError, true},
		{genai.FinishReasonOther, message.FinishReasonUnknown, false},
	}
	for _, tc := range tests {
		got, details := geminiFinishReason(tc.reason, "why")
		if got != tc.want || (details != "") != tc.wantDetails {
			t.Errorf("%s -> %q %q, want %q details=%v", tc.reason, got, details, tc.want, tc.wantDetails)
		}
	}
	got, details := geminiResponseFinish(&genai.GenerateContentResponse{
		PromptFeedback: &genai.GenerateContentResponsePromptFeedback{BlockReason: genai.BlockedReasonSafety},
	})
	if got != message.FinishReasonRefusal || !strings.Contains(details, "SAFETY") {
		t.Fatalf("blocked prompt -> %q %q", got, details)
	}
}

func TestGeminiParallelToolResultsShareOneContentWithIDs(t *testing.T) {
	client := &geminiClient{}
	messages := []message.Message{
		{Role: message.Assistant, Parts: []message.ContentPart{
			message.ToolCall{ID: "a", Name: "view", Input: `{"path":"x"}`, Type: "function", Finished: true},
			message.ToolCall{ID: "b", Name: "view", Input: `{"path":"x"}`, Type: "function", Finished: true},
		}},
		{Role: message.Tool, Parts: []message.ContentPart{
			message.ToolResult{ToolCallID: "a", Content: "one"},
			message.ToolResult{ToolCallID: "b", Content: "two"},
		}},
	}
	contents := client.convertMessages(messages)
	if len(contents) != 2 {
		t.Fatalf("len(contents) = %d, want 2", len(contents))
	}
	parts := contents[1].Parts
	if contents[1].Role != "user" || len(parts) != 2 {
		t.Fatalf("tool content = %+v", contents[1])
	}
	for i, id := range []string{"a", "b"} {
		fr := parts[i].FunctionResponse
		if fr == nil || fr.ID != id || fr.Name != "view" {
			t.Fatalf("part %d = %+v, want id %q name view", i, fr, id)
		}
	}
}

func TestGeminiStreamKeepsIdenticalParallelCalls(t *testing.T) {
	parts := []*genai.Part{
		{FunctionCall: &genai.FunctionCall{Name: "view", Args: map[string]any{"path": "x"}}},
		{FunctionCall: &genai.FunctionCall{Name: "view", Args: map[string]any{"path": "x"}}},
	}
	calls := geminiPartToolCalls(parts)
	if len(calls) != 2 || calls[0].ID == calls[1].ID {
		t.Fatalf("calls = %+v, want two distinct calls", calls)
	}
}

type geminiSchemaTool struct{ info tools.ToolInfo }

func (s geminiSchemaTool) Info() tools.ToolInfo { return s.info }
func (s geminiSchemaTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	return tools.ToolResponse{}, nil
}

func TestGeminiConvertToolsUsesParametersJSONSchema(t *testing.T) {
	g := &geminiClient{}
	decls := g.convertTools([]tools.BaseTool{geminiSchemaTool{info: tools.ToolInfo{
		Name:        "t",
		Description: "d",
		Parameters: map[string]any{
			"level": map[string]any{"type": "integer", "enum": []any{1, 2}},
			"maybe": map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "null"}}},
			"list":  map[string]any{"type": "array", "$schema": "x", "x-vendor": true},
		},
		Required: []string{"level", "missing"},
	}}})
	fd := decls[0].FunctionDeclarations[0]
	if fd.Parameters != nil {
		t.Fatal("Parameters (OpenAPI) must be unset")
	}
	raw, _ := json.Marshal(fd.ParametersJsonSchema)
	var schema map[string]any
	_ = json.Unmarshal(raw, &schema)
	props := schema["properties"].(map[string]any)
	level := props["level"].(map[string]any)
	if level["type"] != "integer" || len(level["enum"].([]any)) != 2 {
		t.Fatalf("integer enum lost: %v", level)
	}
	if _, ok := props["maybe"].(map[string]any)["anyOf"]; !ok {
		t.Fatalf("anyOf lost: %v", props["maybe"])
	}
	list := props["list"].(map[string]any)
	if _, ok := list["$schema"]; ok {
		t.Fatalf("$schema must be dropped: %v", list)
	}
	if _, ok := list["x-vendor"]; ok {
		t.Fatalf("unknown keyword must be dropped: %v", list)
	}
	if list["items"].(map[string]any)["type"] != "string" {
		t.Fatalf("array items default missing: %v", list)
	}
	req := schema["required"].([]any)
	if len(req) != 1 || req[0] != "level" {
		t.Fatalf("required = %v, want [level]", req)
	}
}

func TestGeminiThinkingBudgetClampedToMaxTokens(t *testing.T) {
	g := &geminiClient{
		providerOptions: providerClientOptions{model: models.Model{APIModel: "gemini-2.5-pro"}, maxTokens: 16_000},
		options:         geminiOptions{reasoningEffort: "high"},
	}
	cfg := g.buildThinkingConfig()
	if cfg == nil || cfg.ThinkingBudget == nil || *cfg.ThinkingBudget != 8_000 {
		t.Fatalf("budget = %v, want 8000", cfg)
	}
	g.options.reasoningEffort = ""
	if cfg := g.buildThinkingConfig(); *cfg.ThinkingBudget != -1 {
		t.Fatalf("dynamic budget must not be clamped, got %d", *cfg.ThinkingBudget)
	}
	g.providerOptions.model.APIModel = "gemini-2.5-flash"
	g.options.reasoningEffort = "none"
	if cfg := g.buildThinkingConfig(); *cfg.ThinkingBudget != 0 || cfg.IncludeThoughts {
		t.Fatalf("flash none = %+v, want budget 0 without thoughts", cfg)
	}
}

func TestVertexSettings(t *testing.T) {
	for _, k := range []string{"VERTEXAI_PROJECT", "VERTEXAI_LOCATION", "GOOGLE_CLOUD_PROJECT", "GOOGLE_CLOUD_LOCATION", "GOOGLE_CLOUD_REGION"} {
		t.Setenv(k, "")
	}
	t.Setenv("VERTEXAI_PROJECT", "env-proj")
	if p, l, k := vertexSettings(geminiOptions{}, ""); p != "env-proj" || l != "global" || k != "" {
		t.Fatalf("env project = %q %q %q, want env-proj global", p, l, k)
	}
	if p, l, _ := vertexSettings(geminiOptions{vertexProject: "acct", vertexLocation: "europe-west4"}, ""); p != "acct" || l != "europe-west4" {
		t.Fatalf("account settings = %q %q", p, l)
	}
	t.Setenv("VERTEXAI_PROJECT", "")
	if p, l, k := vertexSettings(geminiOptions{}, "AIza-key"); p != "" || l != "" || k != "AIza-key" {
		t.Fatalf("express mode = %q %q %q", p, l, k)
	}
	if _, _, k := vertexSettings(geminiOptions{}, vertexCredentialSentinel); k != "" {
		t.Fatalf("sentinel used as key: %q", k)
	}
}

// geminiTestServer answers each request with the next handler.
func geminiTestServer(t *testing.T, handlers ...http.HandlerFunc) (*genai.Client, *int32) {
	t.Helper()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir()})
	var n int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		i := int(atomic.AddInt32(&n, 1)) - 1
		if i >= len(handlers) {
			i = len(handlers) - 1
		}
		handlers[i](w, r)
	}))
	t.Cleanup(srv.Close)
	client, err := genai.NewClient(context.Background(), &genai.ClientConfig{
		APIKey:      "k",
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: srv.URL, APIVersion: "v1beta"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return client, &n
}

func jsonReply(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func sseReply(chunks ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			_, _ = io.WriteString(w, "data: "+c+"\n\n")
		}
	}
}

const geminiOKBody = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":1}}`

func TestGeminiSendRetriesRateLimitWithRetryInfo(t *testing.T) {
	client, n := geminiTestServer(t,
		jsonReply(429, `{"error":{"code":429,"status":"RESOURCE_EXHAUSTED","message":"Resource has been exhausted","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"0.01s"}]}}`),
		jsonReply(200, geminiOKBody),
	)
	g := &geminiClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "gemini-2.0-flash"}, maxTokens: 64}, client: client}
	start := time.Now()
	resp, err := g.send(context.Background(), userTextMsg("x"), nil)
	if err != nil || resp.Content != "hi" {
		t.Fatalf("send: %v %+v", err, resp)
	}
	if *n != 2 {
		t.Fatalf("requests = %d, want 2", *n)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("RetryInfo delay not honoured (fell back to long backoff)")
	}
}

func TestGeminiSendRegeneratesMalformedFunctionCallOnce(t *testing.T) {
	malformed := `{"candidates":[{"content":{"role":"model","parts":[]},"finishReason":"MALFORMED_FUNCTION_CALL","finishMessage":"bad"}]}`
	client, n := geminiTestServer(t, jsonReply(200, malformed), jsonReply(200, geminiOKBody))
	g := &geminiClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "gemini-2.0-flash"}, maxTokens: 64}, client: client}
	resp, err := g.send(context.Background(), userTextMsg("x"), nil)
	if err != nil || resp.Content != "hi" || *n != 2 {
		t.Fatalf("send: %v %+v requests=%d", err, resp, *n)
	}

	client, _ = geminiTestServer(t, jsonReply(200, malformed))
	g.client = client
	resp, err = g.send(context.Background(), userTextMsg("x"), nil)
	if err != nil || resp.FinishReason != message.FinishReasonError || !strings.Contains(resp.StopDetails, "MALFORMED_FUNCTION_CALL") {
		t.Fatalf("persistent malformed: %v %+v", err, resp)
	}
}

func TestGeminiStreamDoesNotRetryAfterDeltas(t *testing.T) {
	client, n := geminiTestServer(t,
		sseReply(
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}]}`,
			`{"error":{"code":503,"status":"UNAVAILABLE","message":"overloaded"}}`,
		),
		sseReply(`{"candidates":[{"content":{"role":"model","parts":[{"text":"again"}]},"finishReason":"STOP"}]}`),
	)
	g := &geminiClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "gemini-2.0-flash"}, maxTokens: 64}, client: client}
	var text string
	var gotErr error
	for ev := range g.stream(context.Background(), userTextMsg("x"), nil) {
		switch ev.Type {
		case EventContentDelta:
			text += ev.Content
		case EventError:
			gotErr = ev.Error
		}
	}
	if gotErr == nil || text != "partial" || *n != 1 {
		t.Fatalf("text=%q err=%v requests=%d, want partial + error, 1 request", text, gotErr, *n)
	}
}

func TestGeminiStreamRetriesBeforeDeltasAndReportsUsage(t *testing.T) {
	client, n := geminiTestServer(t,
		jsonReply(503, `{"error":{"code":503,"status":"UNAVAILABLE","message":"overloaded","details":[{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"0.01s"}]}}`),
		sseReply(
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]}}]}`,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"!"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":60,"candidatesTokenCount":2,"thoughtsTokenCount":3}}`,
		),
	)
	g := &geminiClient{providerOptions: providerClientOptions{model: models.Model{APIModel: "gemini-2.0-flash"}, maxTokens: 64}, client: client}
	var final *ProviderResponse
	starts := 0
	for ev := range g.stream(context.Background(), userTextMsg("x"), nil) {
		switch ev.Type {
		case EventContentStart:
			starts++
		case EventError:
			t.Fatalf("unexpected error: %v", ev.Error)
		case EventComplete:
			final = ev.Response
		}
	}
	if final == nil || final.Content != "ok!" || *n != 2 || starts != 1 {
		t.Fatalf("final=%+v requests=%d starts=%d", final, *n, starts)
	}
	if final.Usage.InputTokens != 40 || final.Usage.CacheReadTokens != 60 || final.Usage.OutputTokens != 5 {
		t.Fatalf("usage = %+v", final.Usage)
	}
}

func userTextMsg(s string) []message.Message {
	return []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: s}}}}
}
