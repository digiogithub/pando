package agui

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/rag/kb"
	"github.com/digiogithub/pando/pkg/extension"
)

type auditPolicy struct{}

func (p auditPolicy) ExtensionInfo() extension.Info {
	return extension.Info{ID: "policy.audit", Version: "1.0.0", New: func() extension.Extension { return p }}
}
func (auditPolicy) Priority() int { return 0 }
func (auditPolicy) FilterTools(in []extension.Tool) []extension.Tool {
	var out []extension.Tool
	for _, t := range in {
		if t.Info().Name != "page_denied" {
			out = append(out, t)
		}
	}
	return out
}
func (auditPolicy) InterceptTool(ctx context.Context, call extension.ToolCall, next extension.ToolFunc) (extension.ToolResponse, error) {
	return next(ctx, call)
}

// TestExtensionPolicyAndAGUILists: the filter reaches the page's own tools, and
// an interceptor must not hide the memory tools from the adapter's lists.
func TestExtensionPolicyAndAGUILists(t *testing.T) {
	cfg := newAGUIPoolTestConfig()
	pool := newAGUITestPool(t, cfg)
	reg := extension.NewRegistry()
	reg.Register(auditPolicy{})
	mgr := extension.NewManager(extension.Options{Registry: reg})
	if err := mgr.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	agent.SetExtensionManager(mgr)
	t.Cleanup(func() { agent.SetExtensionManager(nil); mgr.Cleanup() })

	names := toolNameSet(pool.buildToolsLocked(nil, []Tool{{Name: "page_denied"}, {Name: "page_ok"}}))
	if names["page_denied"] || !names["page_ok"] {
		t.Errorf("page tools after the filter: denied=%v ok=%v", names["page_denied"], names["page_ok"])
	}

	set := agent.ApplyExtensionPolicy([]tools.BaseTool{tools.NewGlobTool(), tools.NewMemoryWriteTool(&kb.KBStore{}, true, 30)})
	if got := toolNameSet(filterAGUITools(set, []string{"glob"}, nil, true)); !got["glob"] || got[tools.MemoryWriteToolName] {
		t.Errorf("allow-list [glob] yields %v", got)
	}
	got := filterAGUITools(set, []string{"kb_add_document"}, nil, true)
	if len(got) != 1 {
		t.Fatalf("allow-list [kb_add_document] yields %v", toolNameSet(got))
	}
	if _, intercepted := got[0].(tools.ToolWrapper); !intercepted {
		t.Error("narrowing memory_write dropped its interceptors")
	}
	if _, fact := got[0].Info().Parameters["key"]; fact {
		t.Error("allow-list [kb_add_document] still lets facts be stored")
	}
}
