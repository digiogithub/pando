package models

import "testing"

func TestAnthropicToolSearchCapability(t *testing.T) {
	cases := map[string]bool{
		"claude-opus-5-5":            true,
		"claude-sonnet-5-5":          true,
		"claude-haiku-5-5":           true,
		"claude-fable-5-2":           true,
		"claude-opus-4-8":            true,
		"claude-sonnet-4-6":          true,
		"claude-opus-4-5-20251101":   true,
		"claude-haiku-4-5-20251001":  true,
		"claude-sonnet-4-5":          false,
		"claude-opus-4-1":            false,
		"claude-3-7-sonnet-20250219": false,
		"gpt-5":                      false,
	}
	for id, want := range cases {
		if got := AnthropicCapabilitiesFor(id).ToolSearch; got != want {
			t.Errorf("%s: ToolSearch = %v, want %v", id, got, want)
		}
	}
}
