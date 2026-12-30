package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	llmtools "github.com/digiogithub/pando/internal/llm/tools"
)

// mcpServerExcludedTools lists the tool constructors the internal agent uses
// that `pando mcp-server` deliberately does not expose, each with the reason.
// TestMCPServerToolCatalogDrift fails when the agent gains a tool that is
// neither exposed nor listed here, so the two catalogs cannot drift apart
// silently again (PANDO-EP-0024).
var mcpServerExcludedTools = map[string]string{
	"NewAgentdTools":                "agentd ships its own MCP server with these tools",
	"NewAskUserQuestionTool":        "needs MCP elicitation (PANDO-US-0138)",
	"NewCronCreateTool":             "fires prompts into Pando's own agent loop",
	"NewCronDeleteTool":             "fires prompts into Pando's own agent loop",
	"NewCronListTool":               "fires prompts into Pando's own agent loop",
	"NewScheduleWakeupTool":         "fires prompts into Pando's own agent loop",
	"NewDiagnosticsTool":            "needs LSP, absent in mcp-server (PANDO-US-0139)",
	"NewMesnadaAwaitTool":           "session-bound (PANDO-US-0137)",
	"NewMesnadaNoteTool":            "session-bound (PANDO-US-0137)",
	"NewMesnadaSwarmTool":           "session-bound (PANDO-US-0137)",
	"NewSessionHistoryTool":         "session-bound (PANDO-US-0137)",
	"NewTodoWriteTool":              "session-bound (PANDO-US-0137)",
	"NewSkillTool":                  "session-bound (PANDO-US-0137)",
	"NewSkillProposeTool":           "session-bound (PANDO-US-0137)",
	"NewPandoSetupTool":             "changes Pando's own configuration; admin only",
}

var toolConstructorRe = regexp.MustCompile(`(?:tools|llmtools|evaluatortools)\.(New[A-Za-z0-9]+Tools?)\(`)

func toolConstructorsIn(t *testing.T, files ...string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		for _, m := range toolConstructorRe.FindAllStringSubmatch(string(data), -1) {
			out[m[1]] = true
		}
	}
	return out
}

func TestMCPServerToolCatalogDrift(t *testing.T) {
	agentFiles, err := filepath.Glob(filepath.Join("..", "internal", "llm", "agent", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	for _, f := range agentFiles {
		if !strings.HasSuffix(f, "_test.go") {
			sources = append(sources, f)
		}
	}
	internal := toolConstructorsIn(t, sources...)
	exposed := toolConstructorsIn(t, "mcp_server.go")

	src, err := os.ReadFile("mcp_server.go")
	if err != nil {
		t.Fatal(err)
	}
	// Groups exposed through an agent helper rather than one constructor each.
	if strings.Contains(string(src), "agent.DesignTools(") {
		for name := range internal {
			if strings.HasPrefix(name, "NewDesign") {
				exposed[name] = true
			}
		}
	}
	if strings.Contains(string(src), "agent.LuaTools()") {
		exposed["NewLuaTools"] = true
	}

	var missing, stale []string
	for name := range internal {
		_, excluded := mcpServerExcludedTools[name]
		if !exposed[name] && !excluded {
			missing = append(missing, name)
		}
		if exposed[name] && excluded {
			stale = append(stale, name)
		}
	}
	for name := range mcpServerExcludedTools {
		if !internal[name] {
			stale = append(stale, name+" (no longer used by the agent)")
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("agent tools neither exposed by mcp-server nor excluded with a reason: %v", missing)
	}
	if len(stale) > 0 {
		t.Errorf("stale entries in mcpServerExcludedTools: %v", stale)
	}
}

type namedTool struct {
	llmtools.BaseTool
	name string
}

func (n namedTool) Info() llmtools.ToolInfo { return llmtools.ToolInfo{Name: n.name} }

func toolNames(list []llmtools.BaseTool) []string {
	out := make([]string, 0, len(list))
	for _, t := range list {
		out = append(out, t.Info().Name)
	}
	return out
}

func TestFilterMCPToolsByProfile(t *testing.T) {
	all := []llmtools.BaseTool{
		namedTool{name: "view"}, namedTool{name: "write"}, namedTool{name: "bash"},
		namedTool{name: "web_search"}, namedTool{name: "kb_add_document"},
		namedTool{name: "kb_search_documents"}, namedTool{name: "someserver_tool"},
	}
	cases := map[string][]string{
		"":         toolNames(all),
		"coder":    toolNames(all),
		"readonly": {"view", "web_search", "kb_search_documents"},
		"research": {"web_search", "kb_search_documents"},
		"bogus":    {},
	}
	for profile, want := range cases {
		got := toolNames(filterMCPToolsByProfile(all, profile))
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("profile %q: got %v, want %v", profile, got, want)
		}
	}
	if err := validateMCPToolProfile("bogus"); err == nil {
		t.Error("validateMCPToolProfile accepted an unknown profile")
	}
	for _, p := range []string{"", "coder", "readonly", "research", " ReadOnly "} {
		if err := validateMCPToolProfile(p); err != nil {
			t.Errorf("validateMCPToolProfile(%q): %v", p, err)
		}
	}
}

// Every name in the restricted profiles must be a real tool name, so a
// rename cannot silently drop a tool from them.
func TestMCPProfileNamesAreKnownTools(t *testing.T) {
	root := filepath.Join("..", "internal", "llm")
	var corpus strings.Builder
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			if b, rerr := os.ReadFile(path); rerr == nil {
				corpus.Write(b)
			}
		}
		return nil
	})
	text := corpus.String()
	for name := range readOnlyMCPTools {
		if !strings.Contains(text, `"`+name+`"`) {
			t.Errorf("profile tool %q is not a tool name found under internal/llm", name)
		}
	}
}
