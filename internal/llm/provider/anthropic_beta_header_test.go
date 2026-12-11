package provider

import (
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/llm/models"
)

func TestAnthropicBaseBetaHeaderPerModel(t *testing.T) {
	adaptive := anthropicBaseBetaHeader("claude-opus-5-5")
	if strings.Contains(adaptive, "interleaved-thinking") {
		t.Errorf("adaptive-thinking model must not send interleaved-thinking: %s", adaptive)
	}
	manual := anthropicBaseBetaHeader("claude-sonnet-4-5")
	if !strings.Contains(manual, "interleaved-thinking-2025-05-14") {
		t.Errorf("manual-budget model keeps interleaved-thinking: %s", manual)
	}
	for _, h := range []string{adaptive, manual} {
		if strings.Contains(h, "context-management") {
			t.Errorf("context-management must not be in the base list: %s", h)
		}
		if strings.Contains(h, "claude-code-20250219") {
			t.Errorf("claude-code beta must not be sent: %s", h)
		}
	}
}

func TestRequestBetaHeaderContextManagementOnlyWhenEnabled(t *testing.T) {
	base := anthropicBaseBetaHeader("claude-opus-5-5")
	mk := func(enabled bool) *anthropicClient {
		return &anthropicClient{
			providerOptions: providerClientOptions{model: models.Model{APIModel: "claude-opus-5-5"}},
			options:         anthropicOptions{contextManagement: AnthropicContextManagement{Enabled: enabled}},
			betaHeader:      base,
		}
	}
	if h := mk(false).requestBetaHeader(); strings.Contains(h, anthropicContextManagementBeta) {
		t.Errorf("disabled: header must not carry context-management: %s", h)
	}
	if h := mk(true).requestBetaHeader(); !strings.Contains(h, anthropicContextManagementBeta) {
		t.Errorf("enabled: header must carry context-management: %s", h)
	}
}
