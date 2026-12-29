package cmd

import (
	"fmt"
	"strconv"
)

// codexTokenEnv carries the proxy token to Codex (model_providers.pando.env_key).
const codexTokenEnv = "PANDO_PROXY_TOKEN"

// codexLaunchEnv returns the environment Codex reads the proxy token from.
func codexLaunchEnv(_ string, token string, _ claudeLaunchModels, _ bool) map[string]string {
	return map[string]string{codexTokenEnv: token}
}

// codexLaunchArgs selects a "pando" model provider on the proxy's Responses
// endpoint with -c overrides (TOML values), so ~/.codex/config.toml stays
// untouched.
func codexLaunchArgs(baseURL string, picked claudeLaunchModels) []string {
	toml := strconv.Quote
	args := []string{
		"-c", "model_provider=" + toml("pando"),
		"-c", "model_providers.pando.name=" + toml("Pando"),
		"-c", "model_providers.pando.base_url=" + toml(baseURL+"/v1"),
		"-c", "model_providers.pando.env_key=" + toml(codexTokenEnv),
		"-c", "model_providers.pando.wire_api=" + toml("responses"),
		"-c", "model=" + toml(string(picked.main.ID)),
	}
	if cw := picked.main.ContextWindow; cw > 0 {
		args = append(args, "-c", fmt.Sprintf("model_context_window=%d", cw))
	}
	return args
}
