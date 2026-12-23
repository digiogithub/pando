package page

import (
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/tui/components/settings"
)

func TestNativeServerToolsTUIFields(t *testing.T) {
	cfg := withSettingsSectionsConfig(t)
	section := withNativeServerToolsFields(buildInternalToolsSection(cfg), cfg)
	if got := sectionFieldByKey(t, section, "nativeServerTools.webSearch").Value; got != "false" {
		t.Fatalf("default webSearch = %q, want false", got)
	}
	if info := sectionFieldByKey(t, section, "nativeServerTools.info"); info.Type != settings.FieldNote {
		t.Fatalf("info row = %+v", info)
	}

	for _, f := range []settings.Field{
		{Key: "nativeServerTools.webSearch", Value: "true"},
		{Key: "nativeServerTools.maxUses", Value: "3"},
		{Key: "nativeServerTools.blockedDomains", Value: "bad.com, worse.com"},
	} {
		if err := saveNativeServerTools(f); err != nil {
			t.Fatalf("save %s: %v", f.Key, err)
		}
	}
	n := config.GlobalNativeServerTools()
	if !n.WebSearch || n.MaxUses != 3 || len(n.BlockedDomains) != 2 {
		t.Fatalf("saved = %+v", n)
	}
	if err := saveNativeServerTools(settings.Field{Key: "nativeServerTools.allowedDomains", Value: "a.com"}); err == nil {
		t.Fatal("allowed + blocked domains must be rejected")
	}
	if err := saveNativeServerTools(settings.Field{Key: "nativeServerTools.maxUses", Value: "-1"}); err == nil {
		t.Fatal("negative max uses must be rejected")
	}
	section = withNativeServerToolsFields(buildInternalToolsSection(config.Get()), config.Get())
	if got := sectionFieldByKey(t, section, "nativeServerTools.blockedDomains").Value; got != "bad.com,worse.com" {
		t.Fatalf("reloaded blocked domains = %q", got)
	}
}
