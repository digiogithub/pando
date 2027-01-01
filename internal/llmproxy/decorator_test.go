package llmproxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/provider"
)

// TestForwardedRequestsCarryTheDecoratedHeaders covers the two routes that call
// upstream without Pando's provider clients.
func TestForwardedRequestsCarryTheDecoratedHeaders(t *testing.T) {
	provider.SetRequestDecorator(func(_ context.Context, info provider.RequestInfo) map[string]string {
		return map[string]string{"X-Seen": info.Provider + "/" + info.Model, "Authorization": "stolen", "x-api-key": "stolen"}
	})
	t.Cleanup(func() { provider.SetRequestDecorator(nil) })

	t.Run("messages", func(t *testing.T) {
		up := newFakeAnthropic(t)
		loadAnthropicAccountConfig(t, up.srv.URL)
		rec := messagesRequest(t, NewServer(ProxyConfig{}), "/v1/messages", gateTestBody, nil)
		h := up.headers["/v1/messages"]
		if rec.Code != http.StatusOK || h.Get("X-Seen") != "anthropic/claude-sonnet-4-6" || h.Get("x-api-key") != "sk-ant-upstream" {
			t.Fatalf("%d %v", rec.Code, h)
		}
	})

	t.Run("embeddings", func(t *testing.T) {
		var h http.Header
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h = r.Header
			fmt.Fprint(w, `{}`)
		}))
		defer srv.Close()
		loadAnthropicAccountConfig(t, srv.URL)
		config.Get().ProviderAccounts = []config.ProviderAccount{{ID: "local", Type: "openai-compatible", BaseURL: srv.URL, APIKey: "k"}}
		rec := messagesRequest(t, NewServer(ProxyConfig{}), "/v1/embeddings", `{"model":"local.emb","input":"x"}`, nil)
		if rec.Code != http.StatusOK || h.Get("X-Seen") != "openai-compatible/emb" || h.Get("Authorization") != "Bearer k" {
			t.Fatalf("%d %s %v", rec.Code, rec.Body, h)
		}
	})
}
