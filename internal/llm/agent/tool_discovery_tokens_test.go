package agent

import (
	"encoding/json"
	"testing"

	"github.com/digiogithub/pando/internal/llm/tooldiscovery"
	"github.com/digiogithub/pando/internal/llm/tools"
)

func schemaTokens(list []tools.BaseTool) int {
	n := 0
	for _, t := range list {
		b, _ := json.Marshal(t.Info())
		n += len(b)
	}
	return n / 4
}

// TestDiscoverToolSchemaTokens prints the schema token estimate (chars/4)
// of the all-features built-in set before and after default deferral.
func TestDiscoverToolSchemaTokens(t *testing.T) {
	all := []tools.BaseTool{
		tools.NewBashTool(nil), tools.NewEditTool(nil, nil, nil), tools.NewGlobTool(), tools.NewGrepTool(),
		tools.NewLsTool(), tools.NewViewTool(nil), tools.NewImageCropTool(), tools.NewCacheReadTool(),
		tools.NewCacheStatsTool(), tools.NewSavingsStatsTool(), tools.NewPandoSetupTool(nil, nil),
		tools.NewPatchTool(nil, nil, nil), tools.NewWriteTool(nil, nil, nil), tools.NewTodoWriteTool(),
		tools.NewSessionHistoryTool(), tools.NewAskUserQuestionTool(nil), tools.NewFetchTool(nil),
		tools.NewSourcegraphTool(),
		tools.NewCronCreateTool(nil), tools.NewCronDeleteTool(), tools.NewCronListTool(), tools.NewScheduleWakeupTool(nil),
		tools.NewBrowserNavigateTool(nil), tools.NewBrowserScreenshotTool(), tools.NewBrowserGetContentTool(),
		tools.NewBrowserEvaluateTool(nil), tools.NewBrowserClickTool(), tools.NewBrowserFillTool(),
		tools.NewBrowserScrollTool(), tools.NewBrowserConsoleLogsTool(), tools.NewBrowserNetworkTool(), tools.NewBrowserPDFTool(),
		tools.NewDesktopAppsTool(), tools.NewDesktopObserveTool(), tools.NewDesktopFindTool(), tools.NewDesktopReadTool(),
		tools.NewDesktopClickTool(nil), tools.NewDesktopTypeTool(nil), tools.NewDesktopKeyTool(nil),
		tools.NewDesktopScrollTool(nil), tools.NewDesktopFocusTool(nil), tools.NewDesktopWaitTool(),
		tools.NewDesktopScreenshotTool(nil), tools.NewDesktopClickAtTool(nil),
	}
	all = append(all, DesignTools(nil)...)

	reg := tooldiscovery.NewRegistry()
	for _, tl := range all {
		name := tl.Info().Name
		src := tooldiscovery.ClassifySource(name)
		_ = reg.Register(tl, src, src == tooldiscovery.SourceCore)
	}
	cfg := tooldiscovery.DefaultPolicyConfig()
	cfg.Mode = tooldiscovery.ModeAlways
	search := tools.NewToolSearchTool(tooldiscovery.NewRegistrySearchAdapter(reg), 8)
	visible := tooldiscovery.NewSelectionPolicy(cfg).Apply(reg, search)

	before, after := schemaTokens(all), schemaTokens(visible)
	t.Logf("tools before=%d after=%d; schema tokens before=%d after=%d", len(all), len(visible), before, after)
	if after >= before {
		t.Fatalf("deferral did not reduce schema size: %d >= %d", after, before)
	}
}
