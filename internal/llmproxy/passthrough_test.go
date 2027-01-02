package llmproxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/viper"

	"github.com/digiogithub/pando/internal/config"
)

// fakeAnthropic is a native Messages API server recording what it receives.
type fakeAnthropic struct {
	srv     *httptest.Server
	mu      sync.Mutex
	bodies  map[string]string
	headers map[string]http.Header
	// rateLimit makes /v1/messages answer 429 once.
	rateLimit bool
}

func newFakeAnthropic(t *testing.T) *fakeAnthropic {
	t.Helper()
	f := &fakeAnthropic{bodies: map[string]string{}, headers: map[string]http.Header{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.bodies[r.URL.Path] = string(body)
		f.headers[r.URL.Path] = r.Header.Clone()
		limited := f.rateLimit
		f.rateLimit = false
		f.mu.Unlock()
		switch r.URL.Path {
		case "/v1/messages":
			if limited {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "7")
				w.Header().Set("Anthropic-Ratelimit-Requests-Remaining", "0")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Request-Id", "req_123")
			fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":9000}}}\n\n")
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n")
			fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		case "/v1/messages/count_tokens":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"input_tokens":4242}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAnthropic) got(path string) (string, http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[path], f.headers[path]
}

func loadAnthropicAccountConfig(t *testing.T, baseURL string) {
	t.Helper()
	viper.Reset()
	config.ResetForTests()
	t.Cleanup(func() { viper.Reset(); config.ResetForTests() })
	home, project := t.TempDir(), t.TempDir()
	body := fmt.Sprintf(`{"providerAccounts":[{"id":"anthropic","type":"anthropic","baseUrl":%q,"apiKey":"sk-ant-upstream"}]}`, baseURL)
	if err := os.WriteFile(filepath.Join(project, ".pando.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(config.EnvTrustProject, "1")
	t.Setenv("XDG_CONFIG_HOME", "")
	for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "GROQ_API_KEY", "OPENROUTER_API_KEY", "XAI_API_KEY", "AZURE_OPENAI_ENDPOINT", "OLLAMA_BASE_URL", "OLLAMA_API_KEY", "LLAMACPP_BASE_URL"} {
		t.Setenv(k, "")
	}
	if _, err := config.Load(project, false); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
}

func messagesRequest(t *testing.T, s *LLMProxyServer, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(rec, req)
	return rec
}

func TestMessagesPassthroughToAnthropic(t *testing.T) {
	up := newFakeAnthropic(t)
	loadAnthropicAccountConfig(t, up.srv.URL)
	s := NewServer(ProxyConfig{APIKey: "proxy-token"})

	reqBody := `{"model":"anthropic.claude-sonnet-4-6","max_tokens":64,"stream":true,` +
		`"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral"}}],` +
		`"thinking":{"type":"adaptive"},"context_management":{"edits":[]},` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`
	rec := messagesRequest(t, s, "/v1/messages", reqBody, map[string]string{
		"Authorization":  "Bearer proxy-token",
		"Anthropic-Beta": "beta-a,beta-b",
		"Accept":         "text/event-stream",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"cache_read_input_tokens":9000`) || !strings.Contains(rec.Body.String(), `"type":"thinking"`) {
		t.Fatalf("SSE not relayed verbatim: %s", rec.Body.String())
	}
	if rec.Header().Get("Request-Id") != "req_123" {
		t.Errorf("request-id not relayed: %v", rec.Header())
	}

	sent, h := up.got("/v1/messages")
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(sent), &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["model"]) != `"claude-sonnet-4-6"` {
		t.Errorf("upstream model = %s, want the API model", fields["model"])
	}
	for _, k := range []string{"system", "thinking", "context_management"} {
		if _, ok := fields[k]; !ok {
			t.Errorf("field %q dropped", k)
		}
	}
	if !strings.Contains(string(fields["system"]), "cache_control") {
		t.Errorf("cache_control dropped: %s", fields["system"])
	}
	if h.Get("X-Api-Key") != "sk-ant-upstream" {
		t.Errorf("x-api-key = %q", h.Get("X-Api-Key"))
	}
	if h.Get("Authorization") != "" {
		t.Errorf("proxy token leaked upstream: %q", h.Get("Authorization"))
	}
	if h.Get("Anthropic-Beta") != "beta-a,beta-b" || h.Get("Anthropic-Version") != defaultAnthropicVersion {
		t.Errorf("anthropic headers = beta %q version %q", h.Get("Anthropic-Beta"), h.Get("Anthropic-Version"))
	}

	// Upstream errors are relayed unchanged with their retry headers.
	up.mu.Lock()
	up.rateLimit = true
	up.mu.Unlock()
	rec = messagesRequest(t, s, "/v1/messages", reqBody, map[string]string{"Authorization": "Bearer proxy-token"})
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "7" ||
		rec.Header().Get("Anthropic-Ratelimit-Requests-Remaining") != "0" || !strings.Contains(rec.Body.String(), "rate_limit_error") {
		t.Errorf("429 not relayed: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}

	// count_tokens is answered by the upstream.
	rec = messagesRequest(t, s, "/v1/messages/count_tokens", `{"model":"anthropic.claude-sonnet-4-6","messages":[]}`, map[string]string{"X-Api-Key": "proxy-token"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "4242") {
		t.Errorf("count_tokens = %d %s", rec.Code, rec.Body.String())
	}

	// Without the proxy token nothing reaches the upstream.
	rec = messagesRequest(t, s, "/v1/messages", reqBody, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated request status %d", rec.Code)
	}
}

func TestMessagesTierFallback(t *testing.T) {
	up := newFakeAnthropic(t)
	loadAnthropicAccountConfig(t, up.srv.URL)
	s := NewServer(ProxyConfig{TierModels: map[string]string{"haiku": "anthropic.claude-sonnet-4-6"}})

	rec := messagesRequest(t, s, "/v1/messages", `{"model":"claude-haiku-9-9","max_tokens":8,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	sent, _ := up.got("/v1/messages")
	if !strings.Contains(sent, `"model":"claude-sonnet-4-6"`) {
		t.Errorf("tier fallback not applied: %s", sent)
	}
}

func TestRequestHints(t *testing.T) {
	cases := []struct {
		name, body, class string
		user, vision      bool
	}{
		{"user text", `{"messages":[{"role":"user","content":"hi"}]}`, "", true, false},
		{"tool results only", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"x","content":"ok"}]}]}`, "", false, false},
		{"tool result plus text", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"x"},{"type":"text","text":"also"}]}]}`, "", true, false},
		{"auxiliary request", `{"messages":[{"role":"user","content":"title this"}]}`, "auxiliary", false, false},
		{"subagent", `{"messages":[{"role":"user","content":"task"}]}`, "subagent", false, false},
		{"main with image", `{"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA"}}]}]}`, "main", true, true},
	}
	for _, c := range cases {
		r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		if c.class != "" {
			r.Header.Set("X-Claude-Code-Request-Class", c.class)
		}
		r.Header.Set("X-Claude-Code-Session-Id", "sess-1")
		h := requestHints(r, []byte(c.body))
		if h.UserInitiated != c.user || h.Vision != c.vision || h.SessionID != "sess-1" {
			t.Errorf("%s: hints = %+v", c.name, h)
		}
	}
}

func TestEstimateTokensCountsImagesFlat(t *testing.T) {
	text := []byte(`{"messages":[{"role":"user","content":"` + strings.Repeat("a", 4000) + `"}]}`)
	if n := estimateTokens(text); n < 1000 || n > 1100 {
		t.Errorf("text estimate = %d", n)
	}
	img := []byte(`{"messages":[{"role":"user","content":[{"type":"image","source":{"data":"` + strings.Repeat("A", 2_000_000) + `"}}]}]}`)
	if n := estimateTokens(img); n > 5000 {
		t.Errorf("image estimate = %d, want a flat rate", n)
	}
}

func TestAnthropicProviderErrorMapping(t *testing.T) {
	cases := map[string]struct {
		status int
		typ    string
	}{
		"POST: 429 Too Many Requests":       {429, "rate_limit_error"},
		"upstream overloaded":               {529, "overloaded_error"},
		"prompt is too long: 300000 tokens": {400, "invalid_request_error"},
		"401 Unauthorized":                  {401, "authentication_error"},
		"something odd":                     {500, "api_error"},
	}
	for msg, want := range cases {
		status, typ := anthropicProviderError(errors.New(msg))
		if status != want.status || typ != want.typ {
			t.Errorf("%q -> %d %s, want %d %s", msg, status, typ, want.status, want.typ)
		}
	}
}

func TestModelListCarriesAnthropicFields(t *testing.T) {
	up := newFakeAnthropic(t)
	loadAnthropicAccountConfig(t, up.srv.URL)
	s := NewServer(ProxyConfig{})
	rec := proxyDo(t, s, http.MethodGet, "/v1/models?limit=1000", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var list openAIModelList
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, m := range list.Data {
		if m.ID == "anthropic.claude-sonnet-4-6" {
			if m.Type != "model" || m.DisplayName == "" || !strings.HasPrefix(m.Description, "Pando: anthropic") {
				t.Errorf("entry = %+v", m)
			}
			return
		}
	}
	t.Fatalf("anthropic.claude-sonnet-4-6 not listed")
}
