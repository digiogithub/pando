package tools

import "strings"

// crossModelAliases maps alternative tool names used by different model families
// to the canonical tool names used in Pando. Models trained on Anthropic, OpenAI,
// or other providers may emit tool names that differ from what Pando registers.
//
// Key: alias name the model may call. Value: canonical tool name in Pando.
var crossModelAliases = map[string]string{
	// File reading: Anthropic-trained and OpenAI-trained models use "read"
	"read": "view",

	// File editing: Copilot / GitHub Copilot variants
	"str_replace_editor":     "edit",
	"str_replace_based_edit": "edit",
	"insert_edit_into_file":  "edit",
	"apply_edit":             "edit",

	// File writing / creation
	"create_file":    "write",
	"write_file":     "write",
	"overwrite_file": "write",

	// Shell execution
	"run_command":      "bash",
	"execute_command":  "bash",
	"run_terminal_cmd": "bash",
	"terminal":         "bash",
	"shell":            "bash",

	// File search / glob
	"find_files": "glob",
	"list_files": "glob",
	"find":       "glob",

	// Content search / grep
	"search_files":    "grep",
	"search_in_files": "grep",
	"search_code":     "grep",

	// Names carried over from other harnesses (Claude Code, OpenCode, Cursor,
	// Codex, Cline). Lookup is case-insensitive, so "Bash"/"Read"/"Edit"... resolve too.
	"apply_patch":                 "patch",
	"str_replace_based_edit_tool": "edit",
	"str_replace":                 "edit",
	"multiedit":                   "edit",
	"view_file":                   "view",
	"read_file":                   "view",
	"open_file":                   "view",
	"cat":                         "view",
	"grep_search":                 "grep",
	"codebase_search":             "code_hybrid_search",
	"file_search":                 "glob",
	"bash_command":                "bash",
	"exec_command":                "bash",
	"todo_write":                  "TodoWrite",
	"todowrite":                   "TodoWrite",

	// Web search: the per-engine tools of Pando <= v1.15 and common names
	// from other harnesses. web_search reads the original name to prefer the
	// engine a legacy call asked for.
	"brave_search":      WebSearchToolName,
	"exa_search":        WebSearchToolName,
	"perplexity_search": WebSearchToolName,
	"google_search":     WebSearchToolName,
	"search_web":        WebSearchToolName,
	"websearch":         WebSearchToolName,

	// Directory listing
	"list_directory": "ls",
	"list_dir":       "ls",
	"dir":            "ls",
}

// ResolveToolAlias returns the canonical tool name for the given name.
// If name is already canonical or unknown, it is returned unchanged.
func ResolveToolAlias(name string) string {
	lower := strings.ToLower(name)
	if canonical, ok := crossModelAliases[lower]; ok {
		return canonical
	}
	if canonical, ok := supersededToolAliases[lower]; ok {
		return canonical
	}
	// Case variants of canonical names ("Bash", "Edit", "Grep"...).
	if canonical, ok := canonicalByLower[lower]; ok {
		return canonical
	}
	return name
}

// supersededToolAliases maps Pando's own recall/write tools that the unified
// memory_search / memory_write tools supersede. Unlike crossModelAliases these
// names are real registered tools (deferred behind tool_search), so they must
// not be listed by CrossModelAliasNames: that list is forced non-deferred by
// the discovery policy, which would advertise the very tools this hides.
// findToolForCall only consults an alias when no tool with the exact name is
// in the list, so a visible legacy tool still wins over the alias.
var supersededToolAliases = map[string]string{
	kbSearchDocumentsToolName:        MemorySearchToolName,
	hybridSearchRemembrancesToolName: MemorySearchToolName,
	searchEventsToolName:             MemorySearchToolName,
	recallToolName:                   MemorySearchToolName,
	rememberToolName:                 MemoryWriteToolName,
	kbAddDocumentToolName:            MemoryWriteToolName,
}

// canonicalByLower resolves case variants of Pando's own core tool names.
var canonicalByLower = map[string]string{
	"bash":      "bash",
	"edit":      "edit",
	"view":      "view",
	"write":     "write",
	"patch":     "patch",
	"glob":      "glob",
	"grep":      "grep",
	"ls":        "ls",
	"todowrite": "TodoWrite",
}

// CrossModelAliasNames returns the list of all known alias names (non-canonical).
// Used to ensure aliases are treated as non-deferred in the tool selection policy.
func CrossModelAliasNames() []string {
	names := make([]string, 0, len(crossModelAliases))
	for alias := range crossModelAliases {
		names = append(names, alias)
	}
	return names
}
