package models

import (
	"reflect"
	"testing"
)

func TestAnthropicCapabilitiesFor(t *testing.T) {
	tests := []struct {
		id        string
		known     bool
		adaptive  bool
		effort    bool
		levels    []string
		noDisable bool
		cm        bool
		noSamp    bool
		midSys    bool
		noForced  bool
	}{
		{id: "claude-fable-5-2", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, noDisable: true, cm: true, noSamp: true, midSys: true, noForced: true},
		{id: "claude-fable-5", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, noDisable: true, cm: true, noSamp: true, midSys: true},
		{id: "claude-mythos-5-2", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, noDisable: true, cm: true, noSamp: true, midSys: true, noForced: true},
		{id: "claude-opus-5-5", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, noDisable: true, cm: true, noSamp: true, midSys: true, noForced: true},
		{id: "claude-opus-5", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, cm: true, noSamp: true, midSys: true},
		{id: "claude-sonnet-5-5", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, noDisable: true, cm: true, noSamp: true, midSys: true, noForced: true},
		{id: "claude-sonnet-5", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, cm: true, noSamp: true},
		{id: "claude-haiku-5-5", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, cm: true, noSamp: true, midSys: true},
		{id: "anthropic.claude-opus-4-8", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, cm: true, noSamp: true, midSys: true},
		{id: "global.anthropic.claude-opus-4-7-v1:0", known: true, adaptive: true, effort: true, levels: anthropicFullEfforts, cm: true, noSamp: true},
		{id: "claude-opus-4-6", known: true, adaptive: true, effort: true, levels: anthropic46Levels, cm: true},
		{id: "claude-sonnet-4.6", known: true, adaptive: true, effort: true, levels: anthropic46Levels, cm: true},
		{id: "claude-opus-4-5-20251101", known: true, effort: true, levels: anthropicBaseLevels, cm: true},
		{id: "claude-sonnet-4-5-20250929", known: true, cm: true},
		{id: "claude-haiku-4-5@20251001", known: true, cm: true},
		{id: "claude-opus-4-20250514", known: true, cm: true},
		{id: "claude-3-7-sonnet-latest", known: true},
		{id: "claude-3-5-haiku-20241022", known: true},
		{id: "claude-3-opus-20240229", known: true},
		{id: "gpt-5", known: false},
		{id: "", known: false},
	}
	for _, tc := range tests {
		t.Run(tc.id, func(t *testing.T) {
			c := AnthropicCapabilitiesFor(tc.id)
			if c.Known != tc.known || c.AdaptiveThinking != tc.adaptive || c.EffortParam != tc.effort ||
				c.ThinkingCannotBeDisabled != tc.noDisable || c.ContextManagement != tc.cm ||
				c.NoSampling != tc.noSamp || c.SupportsMidConversationSystem != tc.midSys ||
				c.NoForcedToolChoice != tc.noForced {
				t.Fatalf("caps mismatch for %s: %+v", tc.id, c)
			}
			if !reflect.DeepEqual(c.EffortLevels, tc.levels) {
				t.Fatalf("levels = %v, want %v", c.EffortLevels, tc.levels)
			}
		})
	}
}

func TestClampEffort(t *testing.T) {
	c46 := AnthropicCapabilitiesFor("claude-opus-4-6")
	if got := c46.ClampEffort("xhigh"); got != "high" {
		t.Fatalf("4.6 xhigh -> %q, want high", got)
	}
	if got := c46.ClampEffort("max"); got != "max" {
		t.Fatalf("4.6 max -> %q", got)
	}
	if got := AnthropicCapabilitiesFor("claude-opus-5-5").ClampEffort("XHigh"); got != "xhigh" {
		t.Fatalf("5.5 xhigh -> %q", got)
	}
	if got := AnthropicCapabilitiesFor("claude-sonnet-4-5").ClampEffort("high"); got != "" {
		t.Fatalf("4.5 sonnet has no effort, got %q", got)
	}
	if got := c46.ClampEffort("bogus"); got != "" {
		t.Fatalf("bogus -> %q", got)
	}
}

// Per-model preserved-thinking and mid-conversation system support, checked
// against claude-api shared/model-migration.md and prompt-caching.md.
func TestAnthropicCapsPreservedThinkingAndMidSystem(t *testing.T) {
	tests := []struct {
		id        string
		preserved bool
		midSys    bool
	}{
		{"claude-haiku-5-5", true, true},
		{"claude-sonnet-5-5", true, true},
		{"claude-sonnet-5", false, false},
		{"claude-opus-5-5", true, true},
		{"claude-opus-5", false, true},
		{"claude-opus-4-8", false, true},
		{"claude-opus-4-7", false, false},
		{"claude-fable-5-1", true, true},
		{"claude-fable-5", false, true},
		{"claude-mythos-5-1", true, true},
		{"claude-haiku-4-5", false, false},
	}
	for _, tc := range tests {
		c := AnthropicCapabilitiesFor(tc.id)
		if c.PreservedThinking != tc.preserved || c.SupportsMidConversationSystem != tc.midSys {
			t.Errorf("%s: preserved=%v midSys=%v, want %v/%v", tc.id, c.PreservedThinking, c.SupportsMidConversationSystem, tc.preserved, tc.midSys)
		}
	}
}

func TestAnthropicCapsServerToolVersions(t *testing.T) {
	cases := []struct{ id, search, fetch string }{
		{"claude-opus-5-5", AnthropicWebSearchDynamic, AnthropicWebFetchDynamic},
		{"claude-fable-5-2", AnthropicWebSearchDynamic, AnthropicWebFetchDynamic},
		{"claude-sonnet-4-6", AnthropicWebSearchDynamic, AnthropicWebFetchDynamic},
		{"claude-opus-4-5-20251101", AnthropicWebSearchBasic, AnthropicWebFetchBasic},
		{"claude-haiku-4-5-20251001", AnthropicWebSearchBasic, AnthropicWebFetchBasic},
		{"claude-3-7-sonnet-20250219", "", ""},
		{"gpt-5", "", ""},
	}
	for _, c := range cases {
		caps := AnthropicCapabilitiesFor(c.id)
		if caps.WebSearchToolType != c.search || caps.WebFetchToolType != c.fetch {
			t.Errorf("%s: got %q/%q, want %q/%q", c.id, caps.WebSearchToolType, caps.WebFetchToolType, c.search, c.fetch)
		}
	}
}
