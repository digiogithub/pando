package models

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

type fakeOllama struct {
	shows     map[string]string // model -> /api/show JSON
	ps        string
	showCalls atomic.Int32
}

func (f *fakeOllama) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			var data []map[string]any
			for id := range f.shows {
				data = append(data, map[string]any{"id": id})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		case "/api/ps":
			_, _ = w.Write([]byte(f.ps))
		case "/api/show":
			f.showCalls.Add(1)
			var body struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			resp, ok := f.shows[body.Model]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(resp))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}
}

func TestParseOllamaShow(t *testing.T) {
	info, err := parseOllamaShow([]byte(`{
		"parameters": "stop \"<|im_end|>\"\nnum_ctx                        16384\ntemperature 0.7",
		"model_info": {"general.architecture": "qwen3", "qwen3.context_length": 40960, "qwen3.block_count": 36},
		"capabilities": ["completion", "tools", "thinking"]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if info.MaxContext != 40960 || info.NumCtx != 16384 {
		t.Fatalf("got max=%d num_ctx=%d", info.MaxContext, info.NumCtx)
	}
	if !info.has("tools") || !info.has("thinking") || info.has("vision") {
		t.Fatalf("capabilities = %v", info.Capabilities)
	}
}

func TestOllamaEffectiveContext(t *testing.T) {
	cases := []struct {
		name        string
		info        ollamaShowInfo
		loaded, def int64
		want        int64
	}{
		{"num_ctx wins", ollamaShowInfo{MaxContext: 131072, NumCtx: 32768}, 4096, 4096, 32768},
		{"loaded next", ollamaShowInfo{MaxContext: 131072}, 8192, 4096, 8192},
		{"server default", ollamaShowInfo{MaxContext: 131072}, 0, 4096, 4096},
		{"capped by max", ollamaShowInfo{MaxContext: 2048}, 0, 4096, 2048},
		{"num_ctx capped", ollamaShowInfo{MaxContext: 8192, NumCtx: 65536}, 0, 4096, 8192},
		{"cloud uses max", ollamaShowInfo{MaxContext: 262144, Remote: true}, 0, 4096, 262144},
	}
	for _, c := range cases {
		if got := ollamaEffectiveContext(c.info, c.loaded, c.def); got != c.want {
			t.Errorf("%s: got %d want %d", c.name, got, c.want)
		}
	}
}

func TestFetchOllamaModelsEnrichesContextAndCapabilities(t *testing.T) {
	resetOllamaShowCache()
	t.Setenv("OLLAMA_CONTEXT_LENGTH", "")
	f := &fakeOllama{
		shows: map[string]string{
			// Loaded below its max without num_ctx: reveals the server default.
			"llama3.2:latest":    `{"parameters":"","model_info":{"llama.context_length":131072},"capabilities":["completion","tools"]}`,
			"qwen3:8b":           `{"parameters":"num_ctx 24576","model_info":{"qwen3.context_length":40960},"capabilities":["completion","tools","thinking"]}`,
			"gemma3:4b":          `{"parameters":"","model_info":{"gemma3.context_length":131072},"capabilities":["completion","vision"]}`,
			"gpt-oss:120b-cloud": `{"remote_host":"https://ollama.com:443","model_info":{"gptoss.context_length":131072},"capabilities":["completion","tools","thinking"]}`,
		},
		ps: `{"models":[{"name":"llama3.2:latest","model":"llama3.2:latest","context_length":32768}]}`,
	}
	server := httptest.NewServer(f.handler(t))
	defer server.Close()

	got, err := FetchModelsFromProvider(context.Background(), ProviderOllama, "", "", server.URL)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]FetchedModel{}
	for _, m := range got {
		byID[m.ID] = m
	}
	if m := byID["llama3.2:latest"]; m.ContextWindow != 32768 || m.ToolsUnsupported || m.CanReason {
		t.Errorf("llama3.2 = %+v", m)
	}
	if m := byID["qwen3:8b"]; m.ContextWindow != 24576 || !m.CanReason || m.ToolsUnsupported {
		t.Errorf("qwen3 = %+v", m)
	}
	// Not loaded, no num_ctx: the server default learnt from llama3.2.
	if m := byID["gemma3:4b"]; m.ContextWindow != 32768 || !m.ToolsUnsupported || !m.SupportsAttachments {
		t.Errorf("gemma3 = %+v", m)
	}
	if m := byID["gpt-oss:120b-cloud"]; m.ContextWindow != 131072 {
		t.Errorf("cloud = %+v", m)
	}

	// Second listing is served from the cache.
	calls := f.showCalls.Load()
	if _, err := FetchModelsFromProvider(context.Background(), ProviderOllama, "", "", server.URL); err != nil {
		t.Fatal(err)
	}
	if f.showCalls.Load() != calls {
		t.Errorf("show was called again: %d -> %d", calls, f.showCalls.Load())
	}
}

func TestFetchOllamaModelsDefaultGuessAndEnv(t *testing.T) {
	resetOllamaShowCache()
	f := &fakeOllama{
		shows: map[string]string{
			"mistral:7b": `{"parameters":"","model_info":{"llama.context_length":32768},"capabilities":["completion","tools"]}`,
		},
		ps: `{"models":[]}`,
	}
	server := httptest.NewServer(f.handler(t))
	defer server.Close()

	t.Setenv("OLLAMA_CONTEXT_LENGTH", "")
	got, err := FetchModelsFromProvider(context.Background(), ProviderOllama, "", "", server.URL)
	if err != nil || len(got) != 1 {
		t.Fatalf("got %v, %v", got, err)
	}
	if got[0].ContextWindow != ollamaDefaultContextGuess {
		t.Errorf("default guess = %d", got[0].ContextWindow)
	}

	t.Setenv("OLLAMA_CONTEXT_LENGTH", "16384")
	got, _ = FetchModelsFromProvider(context.Background(), ProviderOllama, "", "", server.URL)
	if got[0].ContextWindow != 16384 {
		t.Errorf("env context = %d", got[0].ContextWindow)
	}
}

func TestApplyFetchedModelDefaultsLocalFallback(t *testing.T) {
	m := Model{Provider: ProviderOllama, APIModel: "x"}
	applyFetchedModelDefaults(&m)
	if m.ContextWindow != localContextWindowFallback {
		t.Fatalf("ollama fallback = %d", m.ContextWindow)
	}
	m = Model{Provider: ProviderOpenAI, APIModel: "x"}
	applyFetchedModelDefaults(&m)
	if m.ContextWindow != genericContextWindowFallback {
		t.Fatalf("openai fallback = %d", m.ContextWindow)
	}
}
