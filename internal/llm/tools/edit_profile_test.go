package tools

import (
	"context"
	"testing"
)

type namedStub struct{ name string }

func (n namedStub) Info() ToolInfo { return ToolInfo{Name: n.name, Description: "d"} }
func (n namedStub) Run(_ context.Context, _ ToolCall) (ToolResponse, error) {
	return NewTextResponse(n.name), nil
}

func names(l []BaseTool) map[string]bool {
	m := map[string]bool{}
	for _, t := range l {
		m[t.Info().Name] = true
	}
	return m
}

func TestEditToolProfileFor(t *testing.T) {
	SetEditToolsMode("auto")
	cases := []struct {
		prov, model string
		edit, patch bool
	}{
		{"openai", "gpt-5.4", false, true},
		{"azure", "gpt-4o", false, true},
		{"copilot", "gpt-5-codex", false, true},
		{"openai", "o3-mini", false, true},
		{"anthropic", "claude-sonnet-4", true, false},
		{"copilot", "claude-sonnet-4.5", true, false},
		{"gemini", "gemini-2.5-pro", true, true},
		{"ollama", "llama3", true, true},
		{"", "", true, true},
	}
	for _, c := range cases {
		p := EditToolProfileFor(c.prov, c.model)
		if p.Edit != c.edit || p.Patch != c.patch {
			t.Errorf("%s/%s = %+v", c.prov, c.model, p)
		}
	}
}

func TestEditToolsModeOverride(t *testing.T) {
	defer SetEditToolsMode("auto")
	SetEditToolsMode("both")
	if p := EditToolProfileFor("openai", "gpt-5"); !p.Edit || !p.Patch {
		t.Fatal("both")
	}
	SetEditToolsMode("edit")
	if p := EditToolProfileFor("openai", "gpt-5"); !p.Edit || p.Patch {
		t.Fatal("edit")
	}
	SetEditToolsMode("bogus")
	if CurrentEditToolsMode() != EditToolsAuto {
		t.Fatal("bogus resets to auto")
	}
}

func TestAdvertisedEditTools(t *testing.T) {
	SetEditToolsMode("auto")
	list := []BaseTool{namedStub{"edit"}, namedStub{"patch"}, namedStub{"write"}, namedStub{"bash"}}
	got := names(AdvertisedEditTools(list, "openai", "gpt-5"))
	if got["edit"] || got["patch"] || !got["apply_patch"] || !got["write"] || !got["bash"] {
		t.Fatalf("openai: %v", got)
	}
	got = names(AdvertisedEditTools(list, "anthropic", "claude-opus-4"))
	if !got["edit"] || got["patch"] || got["apply_patch"] || !got["write"] {
		t.Fatalf("claude: %v", got)
	}
	if len(AdvertisedEditTools(list, "gemini", "gemini-pro")) != 4 {
		t.Fatal("unknown keeps both")
	}
	// Renamed tool still executes the wrapped tool; alias resolves back.
	for _, tl := range AdvertisedEditTools(list, "openai", "gpt-5") {
		if tl.Info().Name == "apply_patch" {
			resp, _ := tl.Run(context.Background(), ToolCall{})
			if resp.Content != "patch" {
				t.Fatalf("delegation: %q", resp.Content)
			}
		}
	}
	if ResolveToolAlias("apply_patch") != "patch" {
		t.Fatal("alias")
	}
}

func TestAdvertisedEditToolsNeverLeavesNoEditTool(t *testing.T) {
	SetEditToolsMode("auto")
	// Claude profile hides patch, but a list with only patch must keep it.
	got := names(AdvertisedEditTools([]BaseTool{namedStub{"patch"}, namedStub{"bash"}}, "anthropic", "claude-opus-4"))
	if !got["patch"] && !got["apply_patch"] {
		t.Fatalf("claude with patch-only list lost its edit tool: %v", got)
	}
	// OpenAI profile hides edit, but a list with only edit must keep it.
	got = names(AdvertisedEditTools([]BaseTool{namedStub{"edit"}, namedStub{"bash"}}, "openai", "gpt-5"))
	if !got["edit"] {
		t.Fatalf("openai with edit-only list lost its edit tool: %v", got)
	}
	// Both present: replacement exists, so the unwanted one is hidden.
	got = names(AdvertisedEditTools([]BaseTool{namedStub{"edit"}, namedStub{"patch"}}, "openai", "gpt-5"))
	if got["edit"] || !got["apply_patch"] {
		t.Fatalf("both present should still filter: %v", got)
	}
}
