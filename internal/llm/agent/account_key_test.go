package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

// TestTitleAndSummaryUseTheCurrentKey: the account's key is replaced while the
// agent runs and the old one stops working.
func TestTitleAndSummaryUseTheCurrentKey(t *testing.T) {
	var mu sync.Mutex
	valid := "old"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ok := r.Header.Get("Authorization") == "Bearer "+valid
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"expired key"}}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "1", "object": "chat.completion", "model": "m",
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "answer"}}},
		})
	}))
	t.Cleanup(srv.Close)

	const id = models.ModelID("acme.m")
	models.SetSupportedModel(models.Model{ID: id, APIModel: "m", Provider: models.ProviderOpenAICompatible,
		AccountID: "acme", ContextWindow: 100_000, DefaultMaxTokens: 1000})
	t.Cleanup(func() { models.DeleteSupportedModels(id) })
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	use := func(key string) {
		agents := map[config.AgentName]config.Agent{}
		for _, n := range []config.AgentName{config.AgentCoder, config.AgentTitle, config.AgentSummarizer} {
			agents[n] = config.Agent{Model: id}
		}
		config.SetForTests(&config.Config{WorkingDir: t.TempDir(), Agents: agents, ProviderAccounts: []config.ProviderAccount{
			{ID: "acme", Type: models.ProviderOpenAICompatible, APIKey: key, BaseURL: srv.URL}}})
	}

	use("old")
	sessions := newPersistSessions()
	svc, err := NewAgent(config.AgentCoder, sessions, newAutoMemMessages(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := svc.(*agent)
	if a.titleProvider == nil || a.summarizeProvider == nil || a.summarizeFallbackProvider == nil {
		t.Fatal("the agent started without its providers")
	}

	// Nothing changed: nothing is rebuilt.
	if a.freshProvider("title", config.AgentTitle, nil) != a.titleProvider ||
		a.freshProvider("summary-fallback", config.AgentCoder, nil) != a.summarizeFallbackProvider {
		t.Error("a provider was rebuilt without a change")
	}
	before := a.provider
	if a.ensureProviders(); a.provider != before {
		t.Error("the turn's provider was rebuilt without a change")
	}

	use("new")
	mu.Lock()
	valid = "new"
	mu.Unlock()

	// The turn itself, which without skills or persona reuses one provider.
	a.ensureProviders()
	turn, err := a.prepareProvider(context.Background(), "hi", "")
	if err != nil {
		t.Fatal(err)
	}
	hi := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	if _, err := turn.SendMessages(context.Background(), hi, nil); err != nil {
		t.Errorf("turn: %v", err)
	}

	if err := a.generateTitle(context.Background(), "s", "hello there"); err != nil {
		t.Errorf("title: %v", err)
	}
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	if _, _, _, err := a.sendSummaryRequest(context.Background(), "s", msgs, summaryModeManual, false); err != nil {
		t.Errorf("summary: %v", err)
	}
	// Without a summary model, the agent's own provider is the one that answers.
	delete(config.Get().Agents, config.AgentSummarizer)
	a.summarizeProvider = nil
	if _, _, _, err := a.sendSummaryRequest(context.Background(), "s", msgs, summaryModeManual, false); err != nil {
		t.Errorf("summary with the agent's provider: %v", err)
	}

	// A refused /compact shows the provider's message, not the URL and the body.
	mu.Lock()
	valid = "none"
	mu.Unlock()
	if _, err := a.messages.Create(context.Background(), "s", message.CreateMessageParams{
		Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	events, err := a.SummarizeStream(context.Background(), "s")
	if err != nil {
		t.Fatal(err)
	}
	var shown error
	for ev := range events {
		if ev.Type == AgentEventTypeError {
			shown = ev.Error
		}
	}
	if shown == nil || !strings.Contains(shown.Error(), "expired key (401 Unauthorized)") || strings.Contains(shown.Error(), srv.URL) {
		t.Errorf("summary error shown: %v", shown)
	}

	// A disabled or removed account is not used, not even with the provider
	// built before, whether the model names its account or only its type.
	for _, accountID := range []string{"acme", ""} {
		m := models.SupportedModels()[id]
		m.AccountID = accountID
		models.SetSupportedModel(m)
		for _, how := range []string{"disabled", "removed"} {
			use("new")
			if how == "disabled" {
				config.Get().ProviderAccounts[0].Disabled = true
			} else {
				config.Get().ProviderAccounts = nil
			}
			if a.freshProvider("title", config.AgentTitle, a.titleProvider) != nil ||
				a.freshProvider("summary-fallback", config.AgentCoder, a.summarizeFallbackProvider) != nil {
				t.Errorf("account ID %q: a %s account is still used", accountID, how)
			}
		}
	}
}

// TestOnlyTheCoderGetsTitleAndSummaryProviders: the other agents are created
// without them and must not gain them later.
func TestOnlyTheCoderGetsTitleAndSummaryProviders(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		asked = append(asked, body.Model)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"1","object":"chat.completion","model":"m","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"answer"}}]}`)
	}))
	t.Cleanup(srv.Close)
	for _, m := range []string{"own", "small"} {
		id := models.ModelID("acme." + m)
		models.SetSupportedModel(models.Model{ID: id, APIModel: m, Provider: models.ProviderOpenAICompatible,
			AccountID: "acme", ContextWindow: 100_000, DefaultMaxTokens: 1000})
		t.Cleanup(func() { models.DeleteSupportedModels(id) })
	}
	prev := config.Get()
	t.Cleanup(func() { config.SetForTests(prev) })
	config.SetForTests(&config.Config{WorkingDir: t.TempDir(), Agents: map[config.AgentName]config.Agent{
		config.AgentTask: {Model: "acme.own"}, config.AgentTitle: {Model: "acme.small"}, config.AgentSummarizer: {Model: "acme.small"},
	}, ProviderAccounts: []config.ProviderAccount{{ID: "acme", Type: models.ProviderOpenAICompatible, APIKey: "k", BaseURL: srv.URL}}})

	svc, err := NewAgent(config.AgentTask, newPersistSessions(), newAutoMemMessages(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a := svc.(*agent)
	if err := a.generateTitle(context.Background(), "s", "hello there"); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 0 {
		t.Errorf("a title was requested: %v", asked)
	}
	msgs := []message.Message{{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: "hi"}}}}
	if _, _, _, err := a.sendSummaryRequest(context.Background(), "s", msgs, summaryModeManual, false); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "own" {
		t.Errorf("summary models = %v, want the agent's own", asked)
	}
}
