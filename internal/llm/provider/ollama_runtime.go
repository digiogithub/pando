package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

// ollamaRuntimeProvider adds Ollama-specific handling around the OpenAI
// compatible client:
//
//   - Tool support guard: a model whose /api/show capabilities lack "tools"
//     (models.Model.ToolsUnsupported) is refused with a clear error when a
//     request carries tools. Ollama would answer 400 "does not support tools";
//     silently dropping the tools instead would leave a coding agent that
//     cannot act and answers as if it had. Requests without tools (title,
//     summarizer) are unaffected.
//   - Keep-alive: Ollama unloads a model 5 minutes after its last request and
//     the /v1 API cannot pass keep_alive. After the last response of a burst
//     (debounced), Pando sends a native /api/generate with no prompt and
//     keep_alive, which only refreshes the unload timer of the loaded model.
//     PANDO_OLLAMA_KEEP_ALIVE sets the duration (default 30m); "off" disables
//     it. Setting OLLAMA_KEEP_ALIVE on the Ollama server also works.
//   - Real context: listing may only guess the context of a model that is not
//     loaded. After the first answered request the model is loaded, so its
//     context is read once from /api/ps; Model() reports it from then on and
//     the registry is updated for new sessions.
type ollamaRuntimeProvider struct {
	inner   Provider
	rawBase string
	apiKey  string

	loadedOnce sync.Once
	loadedCtx  atomic.Int64
}

func newOllamaRuntimeProvider(inner Provider, rawBase, apiKey string) *ollamaRuntimeProvider {
	return &ollamaRuntimeProvider{inner: inner, rawBase: rawBase, apiKey: apiKey}
}

func (o *ollamaRuntimeProvider) providerAgentName() string {
	if n, ok := o.inner.(agentNamer); ok {
		return n.providerAgentName()
	}
	return ""
}

func (o *ollamaRuntimeProvider) Model() models.Model {
	m := o.inner.Model()
	if n := o.loadedCtx.Load(); n > 0 {
		m.ContextWindow = n
	}
	return m
}

func (o *ollamaRuntimeProvider) nativeWebSearchActive() bool {
	return NativeWebSearchActiveFor(o.inner, o.providerAgentName())
}

// refreshLoadedContext reads the context of the now-loaded model once.
func (o *ollamaRuntimeProvider) refreshLoadedContext() {
	o.loadedOnce.Do(func() {
		model := o.inner.Model()
		if model.APIModel == "" || o.rawBase == "" || isOllamaCloudName(model.APIModel) {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), ollamaKeepAliveTimeout)
			defer cancel()
			n := models.OllamaLoadedContext(ctx, o.rawBase, o.apiKey, model.APIModel)
			if n <= 0 || n == model.ContextWindow {
				return
			}
			logging.Debug("Ollama loaded context differs from the listed one", "model", model.APIModel, "listed", model.ContextWindow, "loaded", n)
			o.loadedCtx.Store(n)
			models.RecordOllamaContextWindow(o.rawBase, model.APIModel, n)
		}()
	})
}

func isOllamaCloudName(model string) bool {
	return strings.HasSuffix(model, ":cloud") || strings.HasSuffix(model, "-cloud")
}

// ErrOllamaToolsUnsupported is wrapped by the error returned for a request
// with tools on a model without tool support.
var ErrOllamaToolsUnsupported = fmt.Errorf("model does not support tool calling")

func (o *ollamaRuntimeProvider) checkTools(ts []tools.BaseTool) error {
	m := o.inner.Model()
	if !m.ToolsUnsupported || len(ts) == 0 {
		return nil
	}
	return fmt.Errorf("ollama model %q: %w (its capabilities lack \"tools\", see `ollama show %s`); "+
		"pick a model with tool support (e.g. qwen3, llama3.1+, mistral-small) for agents that use tools",
		m.APIModel, ErrOllamaToolsUnsupported, m.APIModel)
}

func (o *ollamaRuntimeProvider) SendMessages(ctx context.Context, msgs []message.Message, ts []tools.BaseTool) (*ProviderResponse, error) {
	if err := o.checkTools(ts); err != nil {
		return nil, err
	}
	resp, err := o.inner.SendMessages(ctx, msgs, ts)
	if err == nil {
		o.refreshLoadedContext()
	}
	scheduleOllamaKeepAlive(o.rawBase, o.apiKey, o.inner.Model().APIModel)
	return resp, err
}

func (o *ollamaRuntimeProvider) StreamResponse(ctx context.Context, msgs []message.Message, ts []tools.BaseTool) <-chan ProviderEvent {
	if err := o.checkTools(ts); err != nil {
		ch := make(chan ProviderEvent, 1)
		ch <- ProviderEvent{Type: EventError, Error: err}
		close(ch)
		return ch
	}
	in := o.inner.StreamResponse(ctx, msgs, ts)
	out := make(chan ProviderEvent)
	model := o.inner.Model().APIModel
	go func() {
		defer close(out)
		defer scheduleOllamaKeepAlive(o.rawBase, o.apiKey, model)
		for ev := range in {
			if ev.Type == EventComplete {
				o.refreshLoadedContext()
			}
			select {
			case out <- ev:
			case <-ctx.Done():
				for range in {
				}
				return
			}
		}
	}()
	return out
}

// --- keep-alive -------------------------------------------------------------

const (
	defaultOllamaKeepAlive  = "30m"
	ollamaKeepAliveDebounce = 5 * time.Second
	ollamaKeepAliveTimeout  = 10 * time.Second
)

var (
	ollamaKeepAliveMu     sync.Mutex
	ollamaKeepAliveTimers = map[string]*time.Timer{}
	// ollamaKeepAliveDelay is a variable so tests can shorten it.
	ollamaKeepAliveDelay = ollamaKeepAliveDebounce
)

// ollamaKeepAliveValue returns the keep_alive to send, or "" when disabled.
func ollamaKeepAliveValue() string {
	v, set := os.LookupEnv("PANDO_OLLAMA_KEEP_ALIVE")
	if !set {
		return defaultOllamaKeepAlive
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "off", "false", "no", "disabled":
		return ""
	}
	return strings.TrimSpace(v)
}

// scheduleOllamaKeepAlive (re)arms one timer per server and model; it fires
// once the burst of requests is over. A timer holds no goroutine while armed.
func scheduleOllamaKeepAlive(rawBase, apiKey, model string) {
	keepAlive := ollamaKeepAliveValue()
	if keepAlive == "" || rawBase == "" || model == "" || isOllamaCloudName(model) {
		return
	}
	key := rawBase + "\x00" + model
	ollamaKeepAliveMu.Lock()
	defer ollamaKeepAliveMu.Unlock()
	if t, ok := ollamaKeepAliveTimers[key]; ok {
		t.Reset(ollamaKeepAliveDelay)
		return
	}
	ollamaKeepAliveTimers[key] = time.AfterFunc(ollamaKeepAliveDelay, func() {
		ollamaKeepAliveMu.Lock()
		delete(ollamaKeepAliveTimers, key)
		ollamaKeepAliveMu.Unlock()
		pingOllamaKeepAlive(rawBase, apiKey, model, keepAlive)
	})
}

// pingOllamaKeepAlive sends /api/generate with no prompt: Ollama only (re)loads
// the model and sets its unload timer to keepAlive.
func pingOllamaKeepAlive(rawBase, apiKey, model, keepAlive string) {
	endpoint, err := url.JoinPath(rawBase, "api", "generate")
	if err != nil {
		return
	}
	body, _ := json.Marshal(map[string]any{"model": model, "keep_alive": keepAlive})
	ctx, cancel := context.WithTimeout(context.Background(), ollamaKeepAliveTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if k := strings.TrimSpace(apiKey); k != "" {
		req.Header.Set("Authorization", "Bearer "+k)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		logging.Debug("Ollama keep-alive ping failed", "model", model, "error", err)
		return
	}
	resp.Body.Close()
}

// ollamaRawBaseFromOptions returns the native Ollama root URL of the
// configured OpenAI base URL.
func ollamaRawBaseFromOptions(options []OpenAIOption) string {
	configured := openaiOptions{}
	for _, option := range options {
		option(&configured)
	}
	return models.ResolveOllamaRawBaseURL(configured.baseURL)
}
