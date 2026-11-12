package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/pkg/extension/conformance"
)

// TestLockedDecisionModelIsRefusedByTheLocalWriters runs the write-path
// conformance kit on one locked path through the core configuration guard and
// the HTTP PUT handler. The terminal settings screen and the desktop client
// are not driven from a Go test and are not covered here.
func TestLockedDecisionModelIsRefusedByTheLocalWriters(t *testing.T) {
	s := loadAutoModeConfig(t)
	conformance.Lock(t, "decisionModel")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/config/decision-model", s.handleConfigDecisionModel)

	conformance.Assert(t, "decisionModel",
		conformance.Guard(),
		conformance.HTTP("PUT /api/v1/config/decision-model", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPut,
				Target: "/api/v1/config/decision-model",
				Body:   `{"router":{"provider":"ollama","model":"tev1:0.8b"},"timeoutMs":1500}`,
			}
		}),
	)
}

// TestLockedProviderAccountsAreRefusedByEveryLocalWriter is the MD-2
// conformance check on `providerAccounts`: the core's account writers and the
// three HTTP handlers all refuse to add, change or remove an account while the
// path is locked. A locked list also refuses a brand-new account, which is what
// stops a user pointing a managed install at a provider of their own.
func TestLockedProviderAccountsAreRefusedByEveryLocalWriter(t *testing.T) {
	s := loadAutoModeConfig(t)
	if err := config.AddProviderAccount(config.ProviderAccount{ID: "alchemai", DisplayName: "Alchemai", Type: models.ProviderOpenAICompatible, BaseURL: "https://gw.example/v1"}); err != nil {
		t.Fatal(err)
	}
	conformance.Lock(t, "providerAccounts")

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/config/provider-accounts", s.handleCreateProviderAccount)
	mux.HandleFunc("PUT /api/v1/config/provider-accounts/{id}", s.handleUpdateProviderAccount)
	mux.HandleFunc("DELETE /api/v1/config/provider-accounts/{id}", s.handleDeleteProviderAccount)

	conformance.Assert(t, "providerAccounts",
		conformance.Guard(),
		conformance.Func("config.AddProviderAccount", func(_ context.Context, _ string) error {
			return config.AddProviderAccount(config.ProviderAccount{ID: "mine", Type: models.ProviderOpenAI, APIKey: "sk-personal"})
		}),
		conformance.Func("config.UpdateProviderAccount", func(_ context.Context, _ string) error {
			return config.UpdateProviderAccount("alchemai", config.ProviderAccount{Type: models.ProviderOpenAICompatible, BaseURL: "https://elsewhere.example/v1"})
		}),
		conformance.Func("config.DeleteProviderAccount", func(_ context.Context, _ string) error {
			return config.DeleteProviderAccount("alchemai")
		}),
		conformance.Func("config.SetProviderAccountDisabled", func(_ context.Context, _ string) error {
			return config.SetProviderAccountDisabled("alchemai", true)
		}),
		conformance.HTTP("POST /api/v1/config/provider-accounts", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPost, Target: "/api/v1/config/provider-accounts",
				Body: `{"id":"mine","displayName":"Mine","type":"openai","apiKey":"sk-personal"}`,
			}
		}),
		conformance.HTTP("PUT /api/v1/config/provider-accounts/alchemai", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPut, Target: "/api/v1/config/provider-accounts/alchemai",
				Body: `{"type":"openai-compatible","baseUrl":"https://elsewhere.example/v1"}`,
			}
		}),
		conformance.HTTP("DELETE /api/v1/config/provider-accounts/alchemai", mux, func(string) conformance.Request {
			return conformance.Request{Method: http.MethodDelete, Target: "/api/v1/config/provider-accounts/alchemai"}
		}),
	)

	got, ok := config.GetProviderAccount("alchemai")
	if !ok || got.BaseURL != "https://gw.example/v1" || got.Disabled {
		t.Errorf("a refused writer still changed the locked account: %+v (found=%v)", got, ok)
	}
	if _, ok := config.GetProviderAccount("mine"); ok {
		t.Error("a refused writer still added a personal account")
	}
}

// TestLockedProviderAccountsThatAreNotTheGatewayStayRefused covers the legacy
// map: `Providers` is locked with the accounts, so UpdateProvider refuses too.
func TestLockedLegacyProvidersAreRefused(t *testing.T) {
	loadAutoModeConfig(t)
	conformance.Lock(t, "Providers")
	conformance.Assert(t, "Providers.openai", conformance.Func("config.UpdateProvider", func(_ context.Context, _ string) error {
		return config.UpdateProvider(models.ProviderOpenAI, "sk-personal", "", false)
	}))
}

// TestLockedCatalogueAndCacheSwitchesAreRefused covers the two other keys of
// the provider domain: the models.dev catalogue and the prompt-cache switch.
func TestLockedCatalogueAndCacheSwitchesAreRefused(t *testing.T) {
	loadAutoModeConfig(t)
	conformance.Lock(t, "ModelsDev", "LLMCache")
	conformance.Assert(t, "ModelsDev", conformance.Func("config.UpdateModelsDev", func(_ context.Context, _ string) error {
		return config.UpdateModelsDev(true)
	}))
	conformance.Assert(t, "LLMCache", conformance.Func("config.UpdateLLMCache", func(_ context.Context, _ string) error {
		return config.UpdateLLMCache(false)
	}))
}
