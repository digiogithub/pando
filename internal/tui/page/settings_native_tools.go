package page

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/tui/components/settings"
)

// nativeServerToolsInfo explains the provider-native web tools in every
// settings surface (TUI, WebUI): who pays, and what gets hidden.
const nativeServerToolsInfo = "Uses the model provider's own web tools, billed by the provider " +
	"(Anthropic web search: $10 per 1,000 searches plus tokens; OpenAI Responses web search is billed per call). " +
	"Off by default: nothing is sent unless switched on here. While web search is on, Pando's own web_search " +
	"is hidden for Anthropic Claude and OpenAI Responses models; fetch stays available."

// withNativeServerToolsFields appends the global nativeServerTools settings
// to the Tools section.
func withNativeServerToolsFields(section settings.Section, cfg *config.Config) settings.Section {
	n := config.NativeServerTools{}
	if cfg != nil && cfg.NativeServerTools != nil {
		n = *cfg.NativeServerTools
	}
	fields := []settings.Field{
		headerField("nativeServerTools.header", "Provider-native web tools"),
		infoNote("nativeServerTools.info", "Paid provider tools", nativeServerToolsInfo),
		{Label: "Native Web Search", Key: "nativeServerTools.webSearch", Type: settings.FieldToggle, Value: boolString(n.WebSearch),
			Hint: "Anthropic Claude 4.x/5.x (first-party API) and OpenAI Responses models"},
		{Label: "Native Web Fetch", Key: "nativeServerTools.webFetch", Type: settings.FieldToggle, Value: boolString(n.WebFetch),
			Hint: "Anthropic only; fetches URLs already in the conversation"},
		{Label: "Max Uses per Request", Key: "nativeServerTools.maxUses", Type: settings.FieldText, Value: strconv.Itoa(n.MaxUses),
			Hint: "0 = provider default"},
		{Label: "Allowed Domains", Key: "nativeServerTools.allowedDomains", Type: settings.FieldText, Value: strings.Join(n.AllowedDomains, ","),
			Hint: "Comma-separated; leave empty for any. Not combinable with blocked domains"},
		{Label: "Blocked Domains", Key: "nativeServerTools.blockedDomains", Type: settings.FieldText, Value: strings.Join(n.BlockedDomains, ","),
			Hint: "Comma-separated"},
	}
	if cfg != nil {
		var overrides []string
		for name, a := range cfg.Agents {
			if a.NativeServerTools != nil {
				overrides = append(overrides, string(name))
			}
		}
		sort.Strings(overrides)
		if len(overrides) > 0 {
			fields = append(fields, infoNote("nativeServerTools.overrides", "Agent overrides",
				"These agents have their own nativeServerTools block: "+strings.Join(overrides, ", ")))
		}
	}
	section.Fields = append(section.Fields, fields...)
	return section
}

// saveNativeServerTools persists one nativeServerTools.* field.
func saveNativeServerTools(field settings.Field) error {
	n := config.GlobalNativeServerTools()
	switch field.Key {
	case "nativeServerTools.webSearch", "nativeServerTools.webFetch":
		v, err := parseBoolValue(field.Value)
		if err != nil {
			return fmt.Errorf("invalid %s value: %w", field.Label, err)
		}
		if field.Key == "nativeServerTools.webSearch" {
			n.WebSearch = v
		} else {
			n.WebFetch = v
		}
	case "nativeServerTools.maxUses":
		v := strings.TrimSpace(field.Value)
		if v == "" {
			v = "0"
		}
		i, err := strconv.Atoi(v)
		if err != nil || i < 0 {
			return fmt.Errorf("max uses must be a whole number >= 0")
		}
		n.MaxUses = i
	case "nativeServerTools.allowedDomains":
		n.AllowedDomains = splitCommaList(field.Value)
	case "nativeServerTools.blockedDomains":
		n.BlockedDomains = splitCommaList(field.Value)
	default:
		if strings.HasPrefix(field.Key, "nativeServerTools.") {
			return nil // header / notes
		}
		return fmt.Errorf("unsupported native server tools setting %q", field.Key)
	}
	return config.UpdateNativeServerTools(n)
}
