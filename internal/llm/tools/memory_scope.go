package tools

// legacySearchSources maps each recall tool memory_search supersedes to the
// memory_search sources that tool could read.
var legacySearchSources = map[string][]string{
	kbSearchDocumentsToolName:        {memorySourceKB},
	recallToolName:                   {memorySourceMemories},
	searchEventsToolName:             {memorySourceEvents},
	hybridSearchRemembrancesToolName: {memorySourceKB, memorySourceEvents, memorySourceCode},
}

// ScopeUnifiedMemoryTool narrows memory_search or memory_write to what the
// legacy tools they supersede are allowed to do, as decided by keep (called
// with each superseded tool name). It lets a tool allow/deny list written
// against the old names keep meaning the same thing once the unified tool is
// the one offered: allowing kb_search_documents yields a memory_search that
// reads the KB only, never the events or code a wider tool would add.
//
// It returns the scoped tool and true when some capability survives, nil and
// false when none does, and t unchanged and true for any other tool. A unified
// tool it cannot look into is kept only when nothing would be narrowed.
func ScopeUnifiedMemoryTool(t BaseTool, keep func(legacy string) bool) (BaseTool, bool) {
	if w, ok := t.(ToolWrapper); ok {
		if inner := w.UnwrapTool(); inner != nil {
			scoped, kept := ScopeUnifiedMemoryTool(inner, keep)
			if !kept {
				return nil, false
			}
			return w.RewrapTool(scoped), true
		}
	}
	switch u := t.(type) {
	case *MemorySearchTool:
		scoped := &MemorySearchTool{legs: map[string]memoryLeg{}, legacy: map[string]BaseTool{}}
		for legacy, sources := range legacySearchSources {
			if !keep(legacy) {
				continue
			}
			if impl := u.legacy[legacy]; impl != nil {
				scoped.legacy[legacy] = impl
			}
			for _, src := range sources {
				if leg := u.legs[src]; leg != nil {
					scoped.legs[src] = leg
				}
			}
		}
		if len(scoped.legs) == 0 {
			return nil, false
		}
		return scoped, true
	case *MemoryWriteTool:
		scoped := &MemoryWriteTool{}
		if keep(kbAddDocumentToolName) {
			scoped.addDoc = u.addDoc
		}
		if keep(rememberToolName) {
			scoped.remember = u.remember
		}
		if scoped.addDoc == nil && scoped.remember == nil {
			return nil, false
		}
		return scoped, true
	}
	for _, legacy := range SupersededTools(t.Info().Name) {
		if !keep(legacy) {
			return nil, false
		}
	}
	return t, true
}
