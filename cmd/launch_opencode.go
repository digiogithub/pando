package cmd

import (
	"encoding/json"

	"github.com/digiogithub/pando/internal/llm/models"
)

// openCodeProviderID is the provider id the injected opencode config uses;
// models are addressed as "pando/<pando model id>".
const openCodeProviderID = "pando"

// openCodeLaunchEnv returns the environment that points opencode at the
// proxy: OPENCODE_CONFIG_CONTENT holds a "pando" provider backed by
// @ai-sdk/openai-compatible (the proxy's /v1 chat completions endpoint) with
// the picked models, merged by opencode over the user's own config files.
func openCodeLaunchEnv(baseURL, token string, picked claudeLaunchModels, _ bool) map[string]string {
	modelsCfg := map[string]any{}
	add := func(m models.Model) {
		if m.ID == "" {
			return
		}
		entry := map[string]any{"tool_call": true}
		if m.Name != "" {
			entry["name"] = m.Name
		}
		limit := map[string]int64{}
		if m.ContextWindow > 0 {
			limit["context"] = m.ContextWindow
		}
		if m.DefaultMaxTokens > 0 {
			limit["output"] = m.DefaultMaxTokens
		}
		if len(limit) > 0 {
			entry["limit"] = limit
		}
		if m.CanReason {
			entry["reasoning"] = true
		}
		if m.SupportsAttachments {
			entry["attachment"] = true
		}
		modelsCfg[string(m.ID)] = entry
	}
	add(picked.main)
	add(picked.small)

	cfg := map[string]any{
		"$schema": "https://opencode.ai/config.json",
		"provider": map[string]any{
			openCodeProviderID: map[string]any{
				"npm":  "@ai-sdk/openai-compatible",
				"name": "Pando",
				"options": map[string]any{
					"baseURL": baseURL + "/v1",
					"apiKey":  token,
				},
				"models": modelsCfg,
			},
		},
		"model": openCodeProviderID + "/" + string(picked.main.ID),
	}
	if picked.small.ID != "" {
		cfg["small_model"] = openCodeProviderID + "/" + string(picked.small.ID)
	}
	content, _ := json.Marshal(cfg)
	return map[string]string{"OPENCODE_CONFIG_CONTENT": string(content)}
}
