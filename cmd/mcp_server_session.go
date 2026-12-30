package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/digiogithub/pando/internal/logging"
	mesnadaServer "github.com/digiogithub/pando/internal/mesnada/server"
	"github.com/digiogithub/pando/internal/message"
	"github.com/digiogithub/pando/internal/session"
)

// mcpSessionBinder gives every MCP client a Pando session (pando.db) and
// stores its tool calls there as an assistant tool-use message followed by
// the tool result, the same shape Pando's own agent writes. The session then
// shows in the WebUI/TUI/desktop and session_history can search it.
type mcpSessionBinder struct {
	sessions session.Service
	messages message.Service
	policy   *mcpPermissionPolicy
}

func newMCPSessionBinder(sessions session.Service, messages message.Service, policy *mcpPermissionPolicy) mesnadaServer.SessionBinder {
	if sessions == nil || messages == nil {
		return nil
	}
	return &mcpSessionBinder{sessions: sessions, messages: messages, policy: policy}
}

func (b *mcpSessionBinder) Release(sessionID string, peer mesnadaServer.Peer) {
	b.policy.detach(sessionID, peer)
}

func (b *mcpSessionBinder) Bind(ctx context.Context, requested, client string, peer mesnadaServer.Peer) (string, error) {
	id, err := b.bind(ctx, requested, client)
	if err != nil {
		return "", err
	}
	// Permission prompts and ask_user_question of this session go to peer.
	b.policy.attach(id, peer)
	return id, nil
}

func (b *mcpSessionBinder) bind(ctx context.Context, requested, client string) (string, error) {
	if requested != "" {
		s, err := b.sessions.Get(ctx, requested)
		if err != nil {
			return "", fmt.Errorf("Pando session %s not found", requested)
		}
		return s.ID, nil
	}
	client = strings.TrimSpace(client)
	if client == "" {
		client = "client"
	}
	s, err := b.sessions.Create(ctx, "MCP: "+client)
	if err != nil {
		return "", fmt.Errorf("create Pando session: %w", err)
	}
	logging.Info("MCP server: bound client to a new Pando session", "client", client, "session", s.ID)
	return s.ID, nil
}

func (b *mcpSessionBinder) Record(ctx context.Context, sessionID string, call mesnadaServer.ToolCallRecord) {
	_, err := b.messages.Create(ctx, sessionID, message.CreateMessageParams{
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.ToolCall{ID: call.CallID, Name: call.Name, Input: call.Input, Type: "function", Finished: true},
			message.Finish{Reason: message.FinishReasonToolUse, Time: call.Started.Unix()},
		},
	})
	if err == nil {
		_, err = b.messages.Create(ctx, sessionID, message.CreateMessageParams{
			Role: message.Tool,
			Parts: []message.ContentPart{
				message.ToolResult{ToolCallID: call.CallID, Name: call.Name, Content: call.Output, Metadata: call.Metadata, IsError: call.IsError},
			},
		})
	}
	if err != nil {
		logging.Warn("MCP server: could not record tool call", "session", sessionID, "tool", call.Name, "error", err)
	}
}
