package tools

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/pkg/extension/conformance"
)

// TestPandoSetupRefusesALockedPath runs the write-path conformance kit against
// the agent's own setup tool: a path an extension locked is not the model's to
// change either, and the tool must say so in the core's wording.
func TestPandoSetupRefusesALockedPath(t *testing.T) {
	withDecisionModelConfig(t)
	conformance.Lock(t, "decisionModel")

	conformance.Assert(t, "decisionModel",
		conformance.Guard(),
		conformance.ToolText("pando_setup decision-model set", func(_ context.Context, _ string) (string, bool, error) {
			resp := dmRun(t, "set --provider ollama --model tev1:0.8b")
			return resp.Content, resp.IsError, nil
		}),
	)
}
