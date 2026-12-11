package agent

import (
	"context"
	"fmt"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session"
	"github.com/digiogithub/pando/internal/skills"
)

type agentTool struct {
	sessions     session.Service
	messages     message.Service
	lspProvider  tools.LSPProvider
	skillManager *skills.SkillManager
}

const (
	AgentToolName = "agent"
)

type AgentParams struct {
	Prompt string `json:"prompt"`
}

func (b *agentTool) Info() tools.ToolInfo {
	return tools.ToolInfo{
		Name:        AgentToolName,
		Description: "Launch a read-only agent (GlobTool, GrepTool, LS, View) in a fresh context. Each launch costs a full model run plus the tokens of everything it reads, so it pays when a search is broad or open-ended and would otherwise fill your own context with files you will not need. For a known path, a specific symbol, or a few targeted searches, calling View, GlobTool or GrepTool yourself is faster and cheaper.\n\nUsage notes:\n1. Launch several agents in one message only when their questions are independent.\n2. The agent returns a single final message that the user does not see; summarise what matters for the user yourself.\n3. Each invocation is stateless: you cannot send follow-ups and it cannot ask you questions. Brief it completely (what you are trying to learn, what you already know, where to look) and say exactly what it should return.\n4. Treat its report as evidence, not verified fact, when the next step is an edit.\n5. It cannot run Bash, Replace or Edit, so it cannot modify files.",
		Parameters: map[string]any{
			"prompt": map[string]any{
				"type":        "string",
				"description": "The task for the agent to perform",
			},
		},
		Required: []string{"prompt"},
	}
}

func (b *agentTool) Run(ctx context.Context, call tools.ToolCall) (tools.ToolResponse, error) {
	call, err := tools.MustNormalizeToolCallInput(call)
	if err != nil {
		return tools.NewTextErrorResponse(err.Error()), nil
	}

	var params AgentParams
	if err := tools.DecodeToolInput(call.Input, &params); err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error parsing parameters: %s", err)), nil
	}
	if params.Prompt == "" {
		return tools.NewTextErrorResponse("prompt is required"), nil
	}

	sessionID, messageID := tools.GetContextValues(ctx)
	if sessionID == "" || messageID == "" {
		return tools.NewTextErrorResponse("session_id and message_id are required"), nil
	}

	agent, err := NewAgent(config.AgentTask, b.sessions, b.messages, TaskAgentTools(b.lspProvider), b.skillManager)
	if err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error creating agent: %s", err)), nil
	}

	session, err := b.sessions.CreateTaskSession(ctx, call.ID, sessionID, "New Agent Session")
	if err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error creating session: %s", err)), nil
	}

	done, err := agent.Run(ctx, session.ID, params.Prompt)
	if err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error generating agent: %s", err)), nil
	}
	result := <-done
	if result.Error != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error generating agent: %s", result.Error)), nil
	}

	response := result.Message
	if response.Role != message.Assistant {
		return tools.NewTextErrorResponse("no response"), nil
	}

	updatedSession, err := b.sessions.Get(ctx, session.ID)
	if err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error getting session: %s", err)), nil
	}
	parentSession, err := b.sessions.Get(ctx, sessionID)
	if err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error getting parent session: %s", err)), nil
	}

	parentSession.Cost += updatedSession.Cost

	_, err = b.sessions.Save(ctx, parentSession)
	if err != nil {
		return tools.NewTextErrorResponse(fmt.Sprintf("error saving parent session: %s", err)), nil
	}
	return tools.NewTextResponse(response.Content().String()), nil
}

func NewAgentTool(
	Sessions session.Service,
	Messages message.Service,
	lspProvider tools.LSPProvider,
	skillManager *skills.SkillManager,
) tools.BaseTool {
	return &agentTool{
		sessions:     Sessions,
		messages:     Messages,
		lspProvider:  lspProvider,
		skillManager: skillManager,
	}
}
