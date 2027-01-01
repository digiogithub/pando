package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

func TestEveryProviderCarriesTheDecoratedHeaders(t *testing.T) {
	SetRequestDecorator(func(context.Context, RequestInfo) map[string]string {
		return map[string]string{"X-Task-Type": "review"}
	})
	t.Cleanup(func() { SetRequestDecorator(nil) })
	prev := config.Get()
	config.SetForTests(&config.Config{})
	t.Cleanup(func() { config.SetForTests(prev) })
	for _, k := range []string{"VERTEXAI_PROJECT", "GOOGLE_CLOUD_PROJECT", "AWS_BEARER_TOKEN_BEDROCK"} {
		t.Setenv(k, "")
	}
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
	t.Setenv("AWS_ACCESS_KEY_ID", "a")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "b")
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	for _, name := range []string{"openai", "gemini", "vertex", "bedrock-converse", "bedrock-passthrough", "anthropic-passthrough"} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			calls, decorated := 0, 0
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				if r.Header.Get("X-Task-Type") == "review" {
					decorated++
				}
				if auth := r.Header.Get("Authorization"); strings.HasPrefix(auth, "AWS4-") && !strings.Contains(auth, "x-task-type") {
					t.Errorf("the added header is not signed: %s", auth)
				}
				w.WriteHeader(http.StatusBadRequest)
			})
			ctx := context.Background()
			switch name {
			case "openai":
				srv := httptest.NewServer(h)
				defer srv.Close()
				p, err := NewProvider(models.ProviderOpenAI, WithAPIKey("k"), WithModel(models.Model{APIModel: "m"}), WithMaxTokens(10), WithOpenAIOptions(WithOpenAIBaseURL(srv.URL)))
				if err != nil {
					t.Fatal(err)
				}
				_, _ = p.SendMessages(ctx, msgs, nil)
			case "gemini":
				srv := httptest.NewServer(h)
				defer srv.Close()
				p, err := NewProvider(models.ProviderGemini, WithAPIKey("k"), WithModel(models.Model{APIModel: "m"}), WithMaxTokens(10), WithGeminiOptions(WithGeminiBaseURL(srv.URL)))
				if err != nil {
					t.Fatal(err)
				}
				_, _ = p.SendMessages(ctx, msgs, nil)
			case "vertex":
				srv := httptest.NewServer(h)
				defer srv.Close()
				p, err := NewProvider(models.ProviderVertexAI, WithAPIKey("k"), WithModel(models.Model{APIModel: "m"}), WithMaxTokens(10), WithGeminiOptions(WithGeminiBaseURL(srv.URL)))
				if err != nil {
					t.Fatal(err)
				}
				_, _ = p.SendMessages(ctx, msgs, nil)
			case "bedrock-passthrough", "anthropic-passthrough":
				srv := httptest.NewServer(h)
				defer srv.Close()
				up := &AnthropicUpstream{Kind: AnthropicUpstreamAnthropic, APIModel: "m", baseURL: srv.URL}
				if name == "bedrock-passthrough" {
					up = &AnthropicUpstream{Kind: AnthropicUpstreamBedrock, APIModel: "m", bedrock: &bedrockUpstream{region: "us-west-2", base: srv.URL}}
				}
				req, err := up.NewRequest(ctx, "/v1/messages", []byte(`{}`), "2023-06-01", nil, AnthropicRequestHints{})
				if err != nil {
					t.Fatal(err)
				}
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			case "bedrock-converse":
				srv := httptest.NewTLSServer(h)
				defer srv.Close()
				c, err := newBedrockConverseClient(providerClientOptions{model: models.Model{APIModel: "m"}, maxTokens: 10}, bedrockOptions{baseURL: srv.URL, httpClient: srv.Client()}, "us-west-2")
				if err != nil {
					t.Fatal(err)
				}
				_, _ = c.send(ctx, msgs, nil)
			}
			if calls == 0 {
				t.Fatal("setup: the upstream was never called")
			}
			if decorated != calls {
				t.Errorf("%d of %d requests carried the extension header", decorated, calls)
			}
		})
	}
}
