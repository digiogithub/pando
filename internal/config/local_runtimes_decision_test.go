package config

import (
	"errors"
	"testing"
)

// TestDecisionRouterGatedUnderOwnedProviderList pins the decision model gate:
// under an owned provider list a local router (Ollama, or a custom gateway at a
// loopback address) is refused, a hosted one is not, and with no owner nothing
// is refused.
func TestDecisionRouterGatedUnderOwnedProviderList(t *testing.T) {
	ollama := DecisionRouterConfig{Provider: DecisionProviderOllama, Model: "tev1:0.8b"}
	defaultKind := DecisionRouterConfig{Model: "tev1:0.8b"} // empty provider means ollama
	loopback := DecisionRouterConfig{Provider: DecisionProviderCustom, BaseURL: "http://127.0.0.1:4000", Model: "m"}
	remoteCustom := DecisionRouterConfig{Provider: DecisionProviderCustom, BaseURL: "https://gw.example.com", Model: "m"}
	typesafe := DecisionRouterConfig{Provider: DecisionProviderTypeSafe, APIKey: "k", Model: "jev-latest"}

	resetOverlayState(t)
	for name, r := range map[string]DecisionRouterConfig{"ollama": ollama, "default": defaultKind, "loopback": loopback} {
		if err := CheckDecisionRouterAllowed(r); err != nil {
			t.Errorf("no owner: %s refused: %v", name, err)
		}
	}

	setAuthoritativeForTest(t, "providerAccounts")
	for name, r := range map[string]DecisionRouterConfig{"ollama": ollama, "default": defaultKind, "loopback": loopback} {
		if err := CheckDecisionRouterAllowed(r); !errors.Is(err, ErrLocalRuntimeNotAllowed) {
			t.Errorf("owned list: %s not refused (err=%v)", name, err)
		}
	}
	for name, r := range map[string]DecisionRouterConfig{"remote custom": remoteCustom, "typesafe": typesafe} {
		if err := CheckDecisionRouterAllowed(r); err != nil {
			t.Errorf("owned list: hosted %s refused: %v", name, err)
		}
	}
}

// setAuthoritativeForTest declares the given paths authoritative as a loaded
// overlay would, and clears them when the test ends.
func setAuthoritativeForTest(t *testing.T, paths ...string) {
	t.Helper()
	overlayMu.Lock()
	for _, p := range paths {
		authoritative = append(authoritative, authoritativeSubtree{Path: p, Source: "test"})
	}
	overlayMu.Unlock()
	t.Cleanup(func() {
		overlayMu.Lock()
		authoritative = nil
		overlayMu.Unlock()
	})
}
