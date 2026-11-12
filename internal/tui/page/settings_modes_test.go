package page

import (
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/tui/components/settings"
	"github.com/digiogithub/pando/pkg/extension"
)

func modeTestSections(cfg *config.Config) []settings.Section {
	return []settings.Section{buildGeneralSection(cfg), buildAgentsSection(cfg)}
}

func hasKey(sections []settings.Section, title, key string) bool {
	for _, s := range sections {
		if s.Title != title {
			continue
		}
		for _, f := range s.Fields {
			if f.Key == key {
				return true
			}
		}
	}
	return false
}

// MD-3: with modes on offer the General page carries the default operating
// mode (by name) and the coder model row is gone; saving maps the name to its id.
func TestSettingsOffersDefaultModeInPlaceOfModel(t *testing.T) {
	cfg := withTelemetryTUIConfig(t, config.TelemetryConfig{})
	cfg.Agents = map[config.AgentName]config.Agent{config.AgentCoder: {Model: "m1"}}
	modes := []extension.Mode{{ID: "code", Label: "Programming"}, {ID: "write", Label: "Writing"}}

	got := applyOperatingModes(cfg, modeTestSections(cfg), modes, "code")
	if !hasKey(got, "General", operatingModeKey) || hasKey(got, "Agents", "agents.coder.model") {
		t.Fatalf("mode row missing or model row kept")
	}
	if !hasKey(got, "Agents", "agents.task.model") {
		t.Error("only the coder model row may go")
	}
	for _, f := range got[0].Fields {
		if f.Key == operatingModeKey && (f.Value != "Programming" || len(f.Options) != 2) {
			t.Errorf("row = %+v, want the provider default by name", f)
		}
	}

	if err := saveOperatingMode(settings.Field{Key: operatingModeKey, Value: "Writing"}); err == nil {
		t.Error("save without a provider must refuse an unknown name")
	}
}

// A plain Pando (no ModeProvider) is unchanged: the model row stays, no mode row.
func TestSettingsWithoutModesKeepsTheModelRow(t *testing.T) {
	cfg := withTelemetryTUIConfig(t, config.TelemetryConfig{})
	cfg.Agents = map[config.AgentName]config.Agent{config.AgentCoder: {Model: "m1"}}
	got := applyOperatingModes(cfg, modeTestSections(cfg), nil, "")
	if hasKey(got, "General", operatingModeKey) || !hasKey(got, "Agents", "agents.coder.model") {
		t.Fatal("a plain Pando must keep its model row and show no mode row")
	}
}
