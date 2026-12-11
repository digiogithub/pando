package agent

import (
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
)

// agentConfig returns the configured Agent block for name.
func agentConfig(name config.AgentName) (config.Agent, bool) {
	cfg := config.Get()
	if cfg == nil {
		return config.Agent{}, false
	}
	a, ok := cfg.Agents[name]
	return a, ok
}

// lastStepKey marks a request context whose tool calls must be refused: the
// run is on its final allowed step.
type lastStepKey struct{}

// effectiveMaxSteps resolves the step cap of this agent (0 = unlimited).
//
// Defaults: unlimited for the interactive coder, where the user watches the run
// and can cancel or steer it; config.DefaultUnattendedMaxSteps (200) for
// non-interactive runs and for non-coder agents (task/subagent runs), which
// nobody supervises, so a runaway loop is bounded.
func (a *agent) effectiveMaxSteps() int {
	cfgAgent, _ := agentConfig(a.agentName)
	return config.ResolveMaxSteps(a.agentName, cfgAgent, globalNonInteractive)
}

const lastStepNotice = "This is your last step: tools won't run. Reply with what you did, what's left, and what to do next."

// toolRefusedAtLastStep is the tool result for a call made on the last step.
const toolRefusedAtLastStep = "Tool not executed: the step limit for this run was reached. Reply with what you did, what is left, and what to do next."

// unfinishedTodos returns the todo items still pending or in progress.
func unfinishedTodos(sessionID string) []tools.TodoItem {
	var open []tools.TodoItem
	for _, t := range tools.GetSessionTodos(sessionID) {
		if t.Status == "pending" || t.Status == "in_progress" {
			open = append(open, t)
		}
	}
	return open
}

// completionCheckNotice is the single end-of-run reminder when todo items are
// still open.
func completionCheckNotice(open []tools.TodoItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The run is ending with %d unfinished todo item(s):", len(open))
	for _, t := range open {
		fmt.Fprintf(&b, "\n- [%s] %s", t.Status, t.Content)
	}
	b.WriteString("\nEither finish them now, or say what is left and why you are stopping.")
	return b.String()
}

// completionCheckEnabled reports whether the single completion check is on.
func (a *agent) completionCheckEnabled() bool {
	cfgAgent, _ := agentConfig(a.agentName)
	return config.ResolveCompletionCheck(cfgAgent) == config.CompletionCheckLight
}
