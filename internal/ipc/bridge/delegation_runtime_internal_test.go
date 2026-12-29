package bridge

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/ipc/protocol"
	"github.com/digiogithub/pando/internal/llm/agent"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/message"
)

// TestAgentDelegationRunner_ReportsRuntime: the run result (and the cached
// delegation.status payload) carry the model that produced the reply and the
// requested persona (item E2).
func TestAgentDelegationRunner_ReportsRuntime(t *testing.T) {
	sess := &stubSessionCreator{nextID: "sess-rt"}
	agSvc := &stubAgentRunner{
		result: agent.AgentEvent{
			Type: agent.AgentEventTypeResponse,
			Message: message.Message{
				Role:  message.Assistant,
				Model: models.ModelID("anthropic.claude-x"),
				Parts: []message.ContentPart{message.TextContent{Text: "ok"}},
			},
		},
	}
	r := newAgentDelegationRunnerFromDeps(sess, agSvc)
	res, err := r.RunDelegation(context.Background(), protocol.DelegationRunParams{
		Prompt:        "work",
		Persona:       "qa",
		CorrelationID: "corr-rt",
	})
	if err != nil {
		t.Fatalf("RunDelegation: %v", err)
	}
	if res.Model != "anthropic.claude-x" || res.Persona != "qa" {
		t.Fatalf("runtime = (%q, %q), want (anthropic.claude-x, qa)", res.Model, res.Persona)
	}
	st := r.(*agentDelegationRunner).DelegationStatus("corr-rt")
	if st.Model != "anthropic.claude-x" || st.Persona != "qa" {
		t.Fatalf("status runtime = (%q, %q)", st.Model, st.Persona)
	}
}
