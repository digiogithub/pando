package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

type namedTool string

func (n namedTool) Info() tools.ToolInfo { return tools.ToolInfo{Name: string(n)} }
func (namedTool) Run(context.Context, tools.ToolCall) (tools.ToolResponse, error) {
	return tools.ToolResponse{}, nil
}

// recordingProvider is a fake Provider that records the tools it receives and
// answers with a fixed response.
type recordingProvider struct {
	model models.Model
	resp  ProviderResponse
	mu    sync.Mutex
	tools []string
}

func (r *recordingProvider) record(ts []tools.BaseTool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tools = nil
	for _, t := range ts {
		r.tools = append(r.tools, t.Info().Name)
	}
}

func (r *recordingProvider) SendMessages(_ context.Context, _ []message.Message, ts []tools.BaseTool) (*ProviderResponse, error) {
	r.record(ts)
	resp := r.resp
	return &resp, nil
}

func (r *recordingProvider) StreamResponse(_ context.Context, _ []message.Message, ts []tools.BaseTool) <-chan ProviderEvent {
	r.record(ts)
	ch := make(chan ProviderEvent, 2)
	resp := r.resp
	ch <- ProviderEvent{Type: EventContentDelta, Content: resp.Content}
	ch <- ProviderEvent{Type: EventComplete, Response: &resp}
	close(ch)
	return ch
}

func (r *recordingProvider) Model() models.Model { return r.model }

func toolSet(names ...string) []tools.BaseTool {
	out := make([]tools.BaseTool, len(names))
	for i, n := range names {
		out[i] = namedTool(n)
	}
	return out
}

func TestParseTextToolCalls(t *testing.T) {
	allowed := map[string]bool{"view": true, "bash": true}
	content := "Let me look.\n<tool_call>\n{\"name\": \"view\", \"arguments\": {\"file_path\": \"main.go\"}}\n</tool_call>\n" +
		"<tool_call>{\"name\":\"bash\",\"arguments\":\"{\\\"command\\\":\\\"ls\\\"}\"}</tool_call>" +
		"<tool_call>{\"name\":\"rm_rf\",\"arguments\":{}}</tool_call>"
	calls, rest := ParseTextToolCalls(content, allowed)
	if len(calls) != 2 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].Name != "view" || calls[0].Input != `{"file_path": "main.go"}` || !calls[0].Finished || calls[0].ID == "" {
		t.Errorf("call 0 = %+v", calls[0])
	}
	if calls[1].Name != "bash" || calls[1].Input != `{"command":"ls"}` {
		t.Errorf("call 1 = %+v", calls[1])
	}
	if !strings.HasPrefix(rest, "Let me look.") || !strings.Contains(rest, "rm_rf") || strings.Contains(rest, "main.go") {
		t.Errorf("rest = %q", rest)
	}

	// Unterminated final block and code fences.
	calls, _ = ParseTextToolCalls("<tool_call>```json\n{\"name\":\"view\",\"arguments\":{\"file_path\":\"a\"}}\n```", allowed)
	if len(calls) != 1 {
		t.Errorf("unterminated: %+v", calls)
	}

	// Nothing to parse.
	if calls, rest := ParseTextToolCalls("plain <tool_call>not json</tool_call>", allowed); calls != nil || rest != "plain <tool_call>not json</tool_call>" {
		t.Errorf("invalid: %+v %q", calls, rest)
	}
}

func TestCompactProfileFiltersToolsAndRecoversTextCalls(t *testing.T) {
	inner := &recordingProvider{
		model: models.Model{APIModel: "qwen", ContextWindow: 8192},
		resp: ProviderResponse{
			Content:      `<tool_call>{"name":"grep","arguments":{"pattern":"x"}}</tool_call>`,
			FinishReason: message.FinishReasonEndTurn,
		},
	}
	p := wrapCompactProfile(inner)
	all := toolSet("view", "edit", "fetch", "grep", "mesnada_spawn_agent", "tool_search")

	resp, err := p.SendMessages(context.Background(), nil, all)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(inner.tools, ","); got != "view,edit,grep,tool_search" {
		t.Errorf("sent tools = %s", got)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Name != "grep" || resp.FinishReason != message.FinishReasonToolUse || resp.Content != "" {
		t.Errorf("resp = %+v", resp)
	}

	var final *ProviderResponse
	for ev := range p.StreamResponse(context.Background(), nil, all) {
		if ev.Type == EventComplete {
			final = ev.Response
		}
	}
	if final == nil || len(final.ToolCalls) != 1 {
		t.Errorf("stream final = %+v", final)
	}
}

func TestCompactProfileInactiveForLargeWindow(t *testing.T) {
	inner := &recordingProvider{
		model: models.Model{APIModel: "big", ContextWindow: 200_000},
		resp:  ProviderResponse{Content: `<tool_call>{"name":"view","arguments":{}}</tool_call>`},
	}
	p := wrapCompactProfile(inner)
	resp, _ := p.SendMessages(context.Background(), nil, toolSet("view", "fetch"))
	if len(inner.tools) != 2 || len(resp.ToolCalls) != 0 {
		t.Errorf("tools=%v resp=%+v", inner.tools, resp)
	}
}

func TestCompactProfileKeepsCustomToolSets(t *testing.T) {
	got := compactProfileTools(toolSet("custom_a", "custom_b"))
	if len(got) != 2 {
		t.Errorf("custom tool set was emptied: %v", got)
	}
	if len(config.CompactProfileCoreTools()) == 0 {
		t.Fatal("no core tools")
	}
}

func TestOllamaRuntimeRefusesToolsOnToolLessModel(t *testing.T) {
	t.Setenv("PANDO_OLLAMA_KEEP_ALIVE", "off")
	inner := &recordingProvider{model: models.Model{APIModel: "gemma3:4b", ToolsUnsupported: true}}
	p := newOllamaRuntimeProvider(inner, "http://127.0.0.1:1", "")
	if _, err := p.SendMessages(context.Background(), nil, toolSet("view")); !errors.Is(err, ErrOllamaToolsUnsupported) {
		t.Fatalf("err = %v", err)
	}
	var gotErr error
	for ev := range p.StreamResponse(context.Background(), nil, toolSet("view")) {
		if ev.Type == EventError {
			gotErr = ev.Error
		}
	}
	if !errors.Is(gotErr, ErrOllamaToolsUnsupported) {
		t.Fatalf("stream err = %v", gotErr)
	}
	// Without tools (title, summarizer) the request goes through.
	if _, err := p.SendMessages(context.Background(), nil, nil); err != nil {
		t.Fatalf("no-tools request: %v", err)
	}
}

func TestOllamaKeepAlivePingIsDebounced(t *testing.T) {
	t.Setenv("PANDO_OLLAMA_KEEP_ALIVE", "45m")
	old := ollamaKeepAliveDelay
	ollamaKeepAliveDelay = 50 * time.Millisecond
	defer func() { ollamaKeepAliveDelay = old }()

	pings := make(chan map[string]any, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ps" {
			_, _ = w.Write([]byte(`{"models":[]}`))
			return
		}
		if r.URL.Path != "/api/generate" {
			t.Errorf("path %s", r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		pings <- body
		_, _ = w.Write([]byte(`{"done":true}`))
	}))
	defer server.Close()

	inner := &recordingProvider{model: models.Model{APIModel: "qwen3:8b"}}
	p := newOllamaRuntimeProvider(inner, server.URL, "")
	for i := 0; i < 3; i++ {
		for range p.StreamResponse(context.Background(), nil, nil) {
		}
	}
	select {
	case body := <-pings:
		if body["model"] != "qwen3:8b" || body["keep_alive"] != "45m" {
			t.Errorf("ping body = %v", body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no keep-alive ping")
	}
	select {
	case body := <-pings:
		t.Errorf("extra ping %v", body)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestNewProviderFromAccountOllamaRootBaseURL(t *testing.T) {
	t.Setenv("PANDO_OLLAMA_KEEP_ALIVE", "off")
	prev := config.Get()
	config.SetForTests(&config.Config{})
	t.Cleanup(func() { config.SetForTests(prev) })
	var mu sync.Mutex
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The Ollama runtime probes /api/ps asynchronously after a response;
		// that probe can land during the next case, so only chat paths count.
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer server.Close()

	for _, tc := range []struct {
		typ  models.ModelProvider
		want string
	}{
		{models.ProviderOllama, "/v1/chat/completions"},
		{models.ProviderLocal, "/chat/completions"},
	} {
		mu.Lock()
		paths = nil
		mu.Unlock()
		t.Setenv("LOCAL_ENDPOINT", "http://127.0.0.1:1/ignored")
		acc := config.ProviderAccount{ID: "a", Type: tc.typ, BaseURL: server.URL}
		p, err := NewProviderFromAccount(acc, models.Model{APIModel: "m", Provider: tc.typ}, 64, "sys")
		if err != nil {
			t.Fatal(err)
		}
		msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
		if _, err := p.SendMessages(context.Background(), msgs, nil); err != nil {
			t.Fatalf("%s: %v", tc.typ, err)
		}
		mu.Lock()
		got := strings.Join(paths, ",")
		mu.Unlock()
		if got != tc.want {
			t.Errorf("%s: paths = %s, want %s", tc.typ, got, tc.want)
		}
	}
}

func TestOllamaRuntimeLearnsLoadedContext(t *testing.T) {
	t.Setenv("PANDO_OLLAMA_KEEP_ALIVE", "off")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ps" {
			_, _ = w.Write([]byte(`{"models":[{"name":"qwen3:8b","model":"qwen3:8b","context_length":32768}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	models.RegisterDynamicModel(models.Model{ID: "ollama.qwen3:8b", Provider: models.ProviderOllama, APIModel: "qwen3:8b", ContextWindow: 4096})
	t.Cleanup(func() { models.ForgetModelsOfProviders(models.ProviderOllama) })

	inner := &recordingProvider{model: models.Model{APIModel: "qwen3:8b", Provider: models.ProviderOllama, ContextWindow: 4096}}
	p := newOllamaRuntimeProvider(inner, server.URL, "")
	if _, err := p.SendMessages(context.Background(), nil, nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for p.Model().ContextWindow != 32768 {
		if time.Now().After(deadline) {
			t.Fatalf("context window = %d", p.Model().ContextWindow)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if m := models.SupportedModels()["ollama.qwen3:8b"]; m.ContextWindow != 32768 {
		t.Errorf("registry window = %d", m.ContextWindow)
	}
}
