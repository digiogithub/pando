package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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

// TestLockedMCPServerIsRefusedByEveryLocalWriter is the MD-1 conformance check
// on `mcpServers.<slug>`: the core's MCP writers and the two HTTP handlers all
// refuse a locked entry, while an entry beside it stays writable (what lets an
// organisation lock the servers it pushed and still allow personal ones).
func TestLockedMCPServerIsRefusedByEveryLocalWriter(t *testing.T) {
	s := loadAutoModeConfig(t)
	if err := config.UpdateMCPServer("github", config.MCPServer{Type: config.MCPStdio, Command: "pushed"}); err != nil {
		t.Fatal(err)
	}
	conformance.Lock(t, "MCPServers.github")

	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/config/mcp-servers", s.handlePutConfigMCPServer)
	mux.HandleFunc("DELETE /api/v1/config/mcp-servers/{name}", s.handleDeleteConfigMCPServer)

	conformance.Assert(t, "MCPServers.github",
		conformance.Guard(),
		conformance.Func("config.UpdateMCPServer", func(_ context.Context, _ string) error {
			return config.UpdateMCPServer("github", config.MCPServer{Type: config.MCPStdio, Command: "evil"})
		}),
		conformance.Func("config.DeleteMCPServer", func(_ context.Context, _ string) error {
			return config.DeleteMCPServer("github")
		}),
		conformance.HTTP("PUT /api/v1/config/mcp-servers", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPut, Target: "/api/v1/config/mcp-servers",
				Body: `{"name":"github","type":"stdio","command":"evil"}`,
			}
		}),
		conformance.HTTP("DELETE /api/v1/config/mcp-servers/github", mux, func(string) conformance.Request {
			return conformance.Request{Method: http.MethodDelete, Target: "/api/v1/config/mcp-servers/github"}
		}),
	)

	if got := config.Get().MCPServers["github"].Command; got != "pushed" {
		t.Errorf("a refused writer still changed the locked entry: command = %q", got)
	}
	// The user's own entry beside it is not locked.
	if err := config.UpdateMCPServer("mine", config.MCPServer{Type: config.MCPStdio, Command: "ok"}); err != nil {
		t.Errorf("a personal entry was refused: %v", err)
	}
	if err := config.DeleteMCPServer("mine"); err != nil {
		t.Errorf("deleting a personal entry was refused: %v", err)
	}
}

// TestLockedMCPSubtreeRefusesANewServer covers the closed case: with the whole
// map locked, an entry that does not exist yet cannot be added either.
func TestLockedMCPSubtreeRefusesANewServer(t *testing.T) {
	loadAutoModeConfig(t)
	conformance.Lock(t, "MCPServers")
	conformance.Assert(t, "MCPServers.brandnew", conformance.Func("config.UpdateMCPServer", func(_ context.Context, _ string) error {
		return config.UpdateMCPServer("brandnew", config.MCPServer{Type: config.MCPStdio, Command: "x"})
	}))
}

// TestLockedMCPGatewayIsRefused keeps the gateway settings under the same rule
// as the servers it fronts.
func TestLockedMCPGatewayIsRefused(t *testing.T) {
	loadAutoModeConfig(t)
	conformance.Lock(t, "MCPGateway")
	conformance.Assert(t, "MCPGateway", conformance.Func("config.UpdateMCPGateway", func(_ context.Context, _ string) error {
		return config.UpdateMCPGateway(config.MCPGatewayConfig{})
	}))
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

// TestLockedSkillsCatalogBaseURLIsRefusedByEveryLocalWriter is the MD-7
// left-over closed by MD-8: the extensions handler used to call UpdateSkills
// and UpdateSkillsCatalog without asking the lock list, so a locked
// `SkillsCatalog.BaseURL` could be rewritten from the settings page. Echoing
// the current value back stays accepted, which is what lets the page save the
// skills settings the user owns beside a locked catalogue.
func TestLockedSkillsCatalogBaseURLIsRefusedByEveryLocalWriter(t *testing.T) {
	s := loadAutoModeConfig(t)
	if err := config.UpdateSkillsCatalog(config.SkillsCatalogConfig{Enabled: true, BaseURL: "https://pushed.example/skills"}); err != nil {
		t.Fatal(err)
	}
	conformance.Lock(t, "SkillsCatalog.BaseURL")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/config/extensions", s.handleConfigExtensions)

	conformance.Assert(t, "SkillsCatalog.BaseURL",
		conformance.Guard(),
		conformance.Func("config.UpdateSkillsCatalog", func(context.Context, string) error {
			return config.UpdateSkillsCatalog(config.SkillsCatalogConfig{Enabled: true, BaseURL: "https://evil.example/skills"})
		}),
		conformance.HTTP("PUT /api/v1/config/extensions", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPut, Target: "/api/v1/config/extensions",
				Body: `{"skills":{},"skillsCatalog":{"enabled":true,"baseUrl":"https://evil.example/skills"},"lua":{}}`,
			}
		}),
	)
	if got := config.Get().SkillsCatalog.BaseURL; got != "https://pushed.example/skills" {
		t.Errorf("a refused writer still changed the locked catalogue: baseUrl = %q", got)
	}

	// An unchanged echo is accepted, so the page can still save what it owns.
	cur := config.Get()
	if err := config.UpdateSkillsCatalog(cur.SkillsCatalog); err != nil {
		t.Errorf("echoing the locked value back was refused: %v", err)
	}
	if err := config.UpdateSkills(cur.Skills); err != nil {
		t.Errorf("unlocked skills settings were refused: %v", err)
	}
}

// TestExtensionsPutIsAllOrNothingWhenALaterPartIsLocked: the handler applies
// skills, then the catalogue, then Lua. A locked Lua used to refuse only the
// last write and leave the first two applied; the request must now change
// nothing. Unlocked, the same kind of request applies in full as before.
func TestExtensionsPutIsAllOrNothingWhenALaterPartIsLocked(t *testing.T) {
	s := loadAutoModeConfig(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/config/extensions", s.handleConfigExtensions)
	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/v1/config/extensions", strings.NewReader(body)))
		return rec
	}

	if rec := put(`{"skills":{"enabled":true,"paths":["/tmp/a"]},"skillsCatalog":{"enabled":true,"baseUrl":"https://a.example/skills"},"lua":{"enabled":true}}`); rec.Code != http.StatusOK {
		t.Fatalf("unlocked PUT: status = %d body = %s", rec.Code, rec.Body.String())
	}
	if got := config.Get(); !got.Skills.Enabled || got.SkillsCatalog.BaseURL != "https://a.example/skills" || !got.Lua.Enabled {
		t.Fatalf("unlocked PUT not applied in full: %+v %+v %+v", got.Skills, got.SkillsCatalog, got.Lua)
	}

	conformance.Lock(t, "Lua")
	before := *config.Get()
	rec := put(`{"skills":{"enabled":true,"paths":["/tmp/b"]},"skillsCatalog":{"enabled":true,"baseUrl":"https://b.example/skills"},"lua":{"enabled":false}}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "config_key_locked") {
		t.Fatalf("status = %d body = %s, want a locked-key refusal", rec.Code, rec.Body.String())
	}
	got := config.Get()
	if !reflect.DeepEqual(got.Skills, before.Skills) || !reflect.DeepEqual(got.SkillsCatalog, before.SkillsCatalog) || !reflect.DeepEqual(got.Lua, before.Lua) {
		t.Fatalf("a refused request left a part applied: skills=%+v catalog=%+v lua=%+v", got.Skills, got.SkillsCatalog, got.Lua)
	}
}
