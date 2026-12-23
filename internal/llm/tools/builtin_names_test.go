package tools

import "testing"

func TestIsBuiltinTool(t *testing.T) {
	builtin := []string{
		"bash", "edit", "view", "glob", "grep", "ls", "write", "patch",
		"cache_read", "cache_stats", "diagnostics", "tool_search",
		"mesnada_spawn_agent", "mesnada_get_task_output",
		"kb_add_document", "code_find_symbol", "code_get_symbols_overview",
		"hybrid_search_remembrances", "fetch", "exa_search",
		"browser_navigate", "browser_pdf",
	}
	for _, name := range builtin {
		if !IsBuiltinTool(name) {
			t.Errorf("expected %q to be a built-in tool", name)
		}
	}

	notBuiltin := []string{
		"mcp_query_catalog", "mcp_call_tool", // gateway meta-tools, handled separately
		"some_mcp_server_tool", "weather_lookup", "",
	}
	for _, name := range notBuiltin {
		if IsBuiltinTool(name) {
			t.Errorf("expected %q NOT to be a built-in tool", name)
		}
	}
}

func TestDesktopToolsAreBuiltin(t *testing.T) {
	desktopTools := []string{
		DesktopAppsToolName, DesktopObserveToolName, DesktopFindToolName,
		DesktopReadToolName, DesktopClickToolName, DesktopTypeToolName,
		DesktopKeyToolName, DesktopScrollToolName, DesktopFocusToolName,
		DesktopWaitToolName, DesktopScreenshotToolName, DesktopClickAtToolName,
	}
	if len(desktopTools) != 12 {
		t.Fatalf("expected 12 desktop tool names, got %d", len(desktopTools))
	}
	for _, name := range desktopTools {
		if !IsBuiltinTool(name) {
			t.Errorf("expected %q to be a built-in tool", name)
		}
		if _, ok := builtinToolNames[name]; !ok {
			t.Errorf("expected %q to be listed in builtinToolNames", name)
		}
	}
}

func TestBuiltinNamesIncludeImageCropAndMore(t *testing.T) {
	for _, name := range []string{ImageCropToolName, SavingsStatsToolName, AskUserQuestionToolName, ApplyPatchToolName, mesnadaAwaitToolName, kbMarkOutdatedToolName} {
		if !IsBuiltinTool(name) {
			t.Errorf("expected %q to be built-in", name)
		}
	}
}

func TestIsDeferredBuiltin(t *testing.T) {
	deferred := []string{"design_create", "design_critique", "desktop_click", "browser_navigate", "cron_create", "schedule_wakeup",
		"code_index_project", "code_delete_project", "code_reindex_file", "code_index_status", "code_get_project_stats",
		"mesnada_list_tasks", "mesnada_cancel_task", "mesnada_swarm", "pando_setup", "pando_stats", "sourcegraph"}
	for _, n := range deferred {
		if !IsDeferredBuiltin(n) {
			t.Errorf("expected %q deferred", n)
		}
	}
	core := []string{"bash", "view", "edit", "write", "patch", "grep", "glob", "ls", "fetch", "TodoWrite", "AskUserQuestion", "skill",
		"tool_search", "session_history", "brave_search", "exa_search", "kb_search_documents", "kb_add_document", "recall", "remember",
		"mesnada_spawn_agent", "mesnada_get_task", "mesnada_wait_task", "mesnada_await", "code_hybrid_search", "image_crop"}
	for _, n := range core {
		if IsDeferredBuiltin(n) {
			t.Errorf("expected %q NOT deferred", n)
		}
	}
}
