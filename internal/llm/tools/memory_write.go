package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/digiogithub/pando/internal/rag/kb"
)

// MemoryWriteToolName is the single model-facing tool that saves to project
// memory: a key-identified fact (what remember does) or a knowledge-base
// document (what kb_add_document does).
const MemoryWriteToolName = "memory_write"

// memoryWriteLegacyNames are the write tools memory_write supersedes. They stay
// registered (deferred) and their names are aliases of memory_write: a call
// under one of them runs the legacy implementation unchanged.
var memoryWriteLegacyNames = []string{rememberToolName, kbAddDocumentToolName}

// MemoryWriteTool is the unified memory write tool. It delegates to the
// remember and kb_add_document implementations, so both modes keep their
// storage semantics (memory upsert and TTL; front matter, timestamps, file
// mirror and wiki-link feedback).
type MemoryWriteTool struct {
	remember BaseTool // nil when Remembrances.MemoryEnabled is off
	addDoc   BaseTool
}

// NewMemoryWriteTool builds memory_write over store. Fact mode (key) only
// exists when memoriesEnabled.
func NewMemoryWriteTool(store *kb.KBStore, memoriesEnabled bool, memoryTTLDays int) BaseTool {
	t := &MemoryWriteTool{}
	if store == nil {
		return t
	}
	t.addDoc = NewKBAddDocumentTool(store)
	if memoriesEnabled {
		t.remember = NewRememberTool(store, memoryTTLDays)
	}
	return t
}

func (t *MemoryWriteTool) Info() ToolInfo {
	params := map[string]any{
		"content": map[string]any{
			"type":        "string",
			"description": "The fact, or the full document text",
		},
		"file_path": map[string]any{
			"type":        "string",
			"description": "Document mode: unique KB path (e.g. pando/changes/foo.md); same path updates it",
		},
		"tags": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Document mode: tags for filtering",
		},
	}
	desc := "Save to project memory. With file_path: add or update a knowledge-base document (plans, analyses, change summaries), chunked and embedded for memory_search; write [[path-or-name]] wiki links to the documents it builds on."
	if t.remember != nil {
		desc = "Save to project memory. With key: upsert a short durable fact (e.g. key \"project.test_command\"); the same key replaces it. With file_path: add or update a knowledge-base document (plans, analyses, change summaries), chunked and embedded for memory_search; write [[path-or-name]] wiki links to the documents it builds on."
		params["key"] = map[string]any{
			"type":        "string",
			"description": "Fact mode: upsert key, e.g. user.preferred_lang",
		}
		params["scope"] = map[string]any{
			"type":        "string",
			"description": "Fact mode: user/ (default), project/ or session/",
		}
	}
	return ToolInfo{
		Name:        MemoryWriteToolName,
		Description: desc,
		Parameters:  params,
		Required:    []string{"content"},
	}
}

func (t *MemoryWriteTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	if name := strings.ToLower(call.Name); name != "" && name != MemoryWriteToolName && slices.Contains(memoryWriteLegacyNames, name) {
		var legacy BaseTool
		switch name {
		case rememberToolName:
			legacy = t.remember
		case kbAddDocumentToolName:
			legacy = t.addDoc
		}
		if legacy == nil {
			return NewTextErrorResponse(fmt.Sprintf("%s is not available in this configuration; use %s", name, MemoryWriteToolName)), nil
		}
		return legacy.Run(ctx, call)
	}

	var params struct {
		Content  string          `json:"content"`
		Key      string          `json:"key"`
		FilePath string          `json:"file_path"`
		Scope    string          `json:"scope"`
		Tags     json.RawMessage `json:"tags"`
	}
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("Failed to parse parameters: " + err.Error()), nil
	}
	key := strings.TrimSpace(params.Key)
	path := strings.TrimSpace(params.FilePath)
	if strings.TrimSpace(params.Content) == "" {
		return NewTextErrorResponse("content is required"), nil
	}

	switch {
	case key != "" && path != "":
		return NewTextErrorResponse("set either key (a short fact) or file_path (a document), not both"), nil
	case key != "":
		if t.remember == nil {
			return NewTextErrorResponse("key-based memories are disabled (Remembrances.MemoryEnabled); save a document with file_path instead"), nil
		}
		in, _ := json.Marshal(map[string]any{"content": params.Content, "key": key, "scope": params.Scope})
		return t.remember.Run(ctx, ToolCall{ID: call.ID, Name: rememberToolName, Input: string(in)})
	case path != "":
		if t.addDoc == nil {
			return NewTextErrorResponse("the knowledge base is not available"), nil
		}
		input := map[string]any{"file_path": path, "content": params.Content}
		if tags := decodeStringList(params.Tags); len(tags) > 0 {
			input["tags"] = tags
		}
		in, _ := json.Marshal(input)
		return t.addDoc.Run(ctx, ToolCall{ID: call.ID, Name: kbAddDocumentToolName, Input: string(in)})
	default:
		if t.remember != nil {
			return NewTextErrorResponse("key (short fact) or file_path (document) is required"), nil
		}
		return NewTextErrorResponse("file_path is required"), nil
	}
}
