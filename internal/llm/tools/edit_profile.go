package tools

import (
	"context"
	"strings"
	"sync/atomic"
)

// EditToolsMode selects which file-editing tools are advertised to a model.
type EditToolsMode string

const (
	// EditToolsAuto picks per model family: patch (as apply_patch) for OpenAI
	// families, edit for Claude families, both for everything else.
	EditToolsAuto EditToolsMode = "auto"
	// EditToolsBoth advertises edit and patch.
	EditToolsBoth EditToolsMode = "both"
	// EditToolsEdit advertises edit only (plus write).
	EditToolsEdit EditToolsMode = "edit"
	// EditToolsPatch advertises patch (as apply_patch) only (plus write).
	EditToolsPatch EditToolsMode = "patch"
)

// ApplyPatchToolName is the name under which the patch tool is advertised to
// models trained on OpenAI's apply_patch convention. The alias table resolves
// it back to PatchToolName at dispatch.
const ApplyPatchToolName = "apply_patch"

var defaultEditToolsMode atomic.Value // EditToolsMode

func init() { defaultEditToolsMode.Store(EditToolsAuto) }

// SetEditToolsMode sets the package-level default (config option editTools).
// Unknown or empty values reset it to "auto".
func SetEditToolsMode(mode string) {
	switch m := EditToolsMode(strings.ToLower(strings.TrimSpace(mode))); m {
	case EditToolsBoth, EditToolsEdit, EditToolsPatch:
		defaultEditToolsMode.Store(m)
	default:
		defaultEditToolsMode.Store(EditToolsAuto)
	}
}

// CurrentEditToolsMode returns the configured default mode.
func CurrentEditToolsMode() EditToolsMode {
	return defaultEditToolsMode.Load().(EditToolsMode)
}

// EditToolProfile says which edit tools to advertise.
type EditToolProfile struct {
	Edit  bool // advertise edit
	Patch bool // advertise patch (renamed apply_patch)
}

// EditToolProfileFor resolves the profile for a provider and model ID using the
// package-level mode.
func EditToolProfileFor(provider, modelID string) EditToolProfile {
	return EditToolProfileForMode(CurrentEditToolsMode(), provider, modelID)
}

// EditToolProfileForMode resolves the profile for an explicit mode.
func EditToolProfileForMode(mode EditToolsMode, provider, modelID string) EditToolProfile {
	switch mode {
	case EditToolsBoth:
		return EditToolProfile{Edit: true, Patch: true}
	case EditToolsEdit:
		return EditToolProfile{Edit: true}
	case EditToolsPatch:
		return EditToolProfile{Patch: true}
	}
	switch {
	case isOpenAIPatchFamily(provider, modelID):
		return EditToolProfile{Patch: true}
	case isClaudeFamily(modelID):
		return EditToolProfile{Edit: true}
	}
	return EditToolProfile{Edit: true, Patch: true}
}

func baseModelName(modelID string) string {
	m := strings.ToLower(modelID)
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	return m
}

func isClaudeFamily(modelID string) bool {
	return strings.Contains(strings.ToLower(modelID), "claude")
}

// isOpenAIPatchFamily reports GPT, o-series and codex models served by OpenAI,
// Azure or Copilot (and OpenAI-compatible gateways exposing those model names).
func isOpenAIPatchFamily(provider, modelID string) bool {
	switch strings.ToLower(provider) {
	case "openai", "azure", "copilot", "openrouter", "openai-compatible":
	default:
		return false
	}
	m := baseModelName(modelID)
	if strings.HasPrefix(m, "gpt-") || strings.HasPrefix(m, "gpt5") || strings.Contains(m, "codex") {
		return true
	}
	// o1, o3, o4-mini ...
	if len(m) >= 2 && m[0] == 'o' && m[1] >= '0' && m[1] <= '9' {
		return true
	}
	return false
}

const applyPatchDescription = `Edit files with a patch. Use this tool for every code change: create, modify, move, rename or delete files.

The patch_text argument is a V4A patch wrapped in an envelope:

*** Begin Patch
[ one or more file sections ]
*** End Patch

Each file section starts with one header:
*** Add File: <path>      then every line of the new file prefixed with +
*** Delete File: <path>
*** Update File: <path>   optionally followed by *** Move to: <new path>, then hunks

A hunk starts with @@ (optionally followed by a line such as a class or function header that locates it), then lines prefixed with a space (context), - (remove) or + (add). Give about 3 lines of context above and below each change, and add a second @@ header when the context is not unique. End a hunk that touches the end of the file with *** End of File.

Example:
*** Begin Patch
*** Update File: src/app.go
@@ func main() {
 	setup()
-	run()
+	run(ctx)
 	shutdown()
*** End Patch

Paths are relative to the working directory (absolute paths are accepted). All sections are applied together; if one fails, nothing is written. View a file before patching it so the context lines match exactly.`

// renamedTool advertises a tool under another name and description while
// delegating execution to the wrapped tool.
type renamedTool struct {
	BaseTool
	name        string
	description string
}

func (r *renamedTool) Info() ToolInfo {
	info := r.BaseTool.Info()
	info.Name = r.name
	if r.description != "" {
		info.Description = r.description
	}
	return info
}

func (r *renamedTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	return r.BaseTool.Run(ctx, call)
}

// AdvertisedEditTools filters and renames the edit tools of list for the given
// model. Only the advertised list changes: the caller must keep dispatching
// against the full list, so a hidden tool still executes when called by name.
// The input slice is not modified.
func AdvertisedEditTools(list []BaseTool, provider, modelID string) []BaseTool {
	profile := EditToolProfileFor(provider, modelID)
	if profile.Edit && profile.Patch {
		return list
	}
	// A tool is hidden only when its replacement is in the list, so a trimmed
	// list never ends up without an edit-capable tool.
	var hasEdit, hasPatch bool
	for _, t := range list {
		switch t.Info().Name {
		case EditToolName:
			hasEdit = true
		case PatchToolName:
			hasPatch = true
		}
	}
	hideEdit := !profile.Edit && hasPatch && profile.Patch
	hidePatch := !profile.Patch && hasEdit && profile.Edit
	out := make([]BaseTool, 0, len(list))
	for _, t := range list {
		switch t.Info().Name {
		case EditToolName:
			if hideEdit {
				continue
			}
		case PatchToolName:
			if hidePatch {
				continue
			}
			t = &renamedTool{BaseTool: t, name: ApplyPatchToolName, description: applyPatchDescription}
		}
		out = append(out, t)
	}
	return out
}
