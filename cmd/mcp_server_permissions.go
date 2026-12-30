package cmd

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/logging"
	mesnadaServer "github.com/digiogithub/pando/internal/mesnada/server"
	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/pubsub"
	"github.com/digiogithub/pando/internal/userinput"
)

// MCP server permission modes ([MCPServer] Permissions, --permissions).
const (
	mcpPermAsk  = "ask"  // ask the client's user through MCP elicitation; deny when it cannot be asked
	mcpPermAuto = "auto" // approve every request (the old behaviour); explicit and loopback only
	mcpPermDeny = "deny" // refuse every request
)

// mcpElicitTimeout bounds how long a tool call waits for the person behind
// the client to answer a prompt.
var mcpElicitTimeout = 5 * time.Minute

func normalizeMCPPermissionMode(mode string) (string, error) {
	switch m := strings.ToLower(strings.TrimSpace(mode)); m {
	case "":
		return mcpPermAsk, nil
	case mcpPermAsk, mcpPermAuto, mcpPermDeny:
		return m, nil
	}
	return "", fmt.Errorf("unknown MCP permissions mode %q (want ask, auto or deny)", mode)
}

// validateMCPPermissionMode keeps "auto" off any HTTP listener that is not
// loopback: approving every tool call for a network-facing port is never a
// default anyone should inherit.
func validateMCPPermissionMode(mode string, httpEnabled bool, host string) error {
	if mode == mcpPermAuto && httpEnabled && !isLoopbackMCPHost(host) {
		return fmt.Errorf("MCP permissions mode \"auto\" is only allowed when the HTTP transport binds to loopback (host %q)", host)
	}
	return nil
}

// mcpPermissionPolicy answers Pando's permission prompts and ask_user_question
// for the MCP clients bound to Pando sessions.
type mcpPermissionPolicy struct {
	mode        string
	permissions permission.Service
	// instance is set for the endpoint inside a running Pando: prompts of a
	// client that cannot be asked go to Pando's own UI instead of being
	// denied, and "auto" approves only the bound sessions (never the whole
	// app).
	instance bool

	mu     sync.Mutex
	peers  map[string]mesnadaServer.Peer // Pando session -> client
	grants map[string]bool               // "allow for session" grants
}

func newMCPPermissionPolicy(mode string, permissions permission.Service) *mcpPermissionPolicy {
	return &mcpPermissionPolicy{
		mode:        mode,
		permissions: permissions,
		peers:       map[string]mesnadaServer.Peer{},
		grants:      map[string]bool{},
	}
}

// attach routes the Pando session's prompts to peer. In "auto" nothing is
// attached: the global auto-approve answers.
func (p *mcpPermissionPolicy) attach(sessionID string, peer mesnadaServer.Peer) {
	if p == nil || p.permissions == nil {
		return
	}
	if p.mode == mcpPermAuto {
		if !p.instance {
			return // mcp-server: the global auto-approve answers
		}
		p.mu.Lock()
		p.peers[sessionID] = peer
		p.mu.Unlock()
		p.permissions.RegisterSessionHandler(sessionID, func(req permission.CreatePermissionRequest) bool {
			return !req.NeverAutoApprove
		})
		return
	}
	if p.instance && p.mode == mcpPermAsk && !peer.ElicitationDeclared() {
		// No handler: the request is published to Pando's UI, which asks.
		return
	}
	p.mu.Lock()
	p.peers[sessionID] = peer
	p.mu.Unlock()
	p.permissions.RegisterSessionHandler(sessionID, func(req permission.CreatePermissionRequest) bool {
		return p.decide(sessionID, peer, req)
	})
}

// detach drops the routing when peer is still the session's client.
func (p *mcpPermissionPolicy) detach(sessionID string, peer mesnadaServer.Peer) {
	if p == nil || p.permissions == nil || (p.mode == mcpPermAuto && !p.instance) {
		return
	}
	p.mu.Lock()
	current, ok := p.peers[sessionID]
	if ok && current == peer {
		delete(p.peers, sessionID)
		for k := range p.grants {
			if strings.HasPrefix(k, sessionID+"\x00") {
				delete(p.grants, k)
			}
		}
	}
	p.mu.Unlock()
	if ok && current == peer {
		p.permissions.UnregisterSessionHandler(sessionID)
	}
}

func (p *mcpPermissionPolicy) peer(sessionID string) mesnadaServer.Peer {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.peers[sessionID]
}

func grantKey(sessionID string, req permission.CreatePermissionRequest) string {
	return strings.Join([]string{sessionID, req.ToolName, req.Action, req.Path, req.GrantKey}, "\x00")
}

// sessionGrantAllowed mirrors the permission service: a NeverAutoApprove or
// ForcePrompt request only reuses a grant scoped by a GrantKey.
func sessionGrantAllowed(req permission.CreatePermissionRequest) bool {
	return !(req.NeverAutoApprove || req.ForcePrompt) || req.GrantKey != ""
}

const (
	decisionAllowOnce    = "allow_once"
	decisionAllowSession = "allow_session"
	decisionDeny         = "deny"
)

func (p *mcpPermissionPolicy) decide(sessionID string, peer mesnadaServer.Peer, req permission.CreatePermissionRequest) bool {
	if p.mode == mcpPermDeny {
		logging.Info("MCP server: permission denied by mode", "tool", req.ToolName, "action", req.Action)
		return false
	}
	key := grantKey(sessionID, req)
	if sessionGrantAllowed(req) {
		p.mu.Lock()
		granted := p.grants[key]
		p.mu.Unlock()
		if granted {
			return true
		}
	}

	choices := []string{decisionAllowOnce}
	labels := []string{"Allow once"}
	if sessionGrantAllowed(req) {
		choices = append(choices, decisionAllowSession)
		labels = append(labels, "Allow for this session")
	}
	choices = append(choices, decisionDeny)
	labels = append(labels, "Deny")

	ctx, cancel := context.WithTimeout(context.Background(), mcpElicitTimeout)
	defer cancel()
	res, err := peer.Elicit(ctx, permissionPromptText(req), map[string]any{
		"type": "object",
		"properties": map[string]any{
			"decision": map[string]any{
				"type":        "string",
				"title":       "Decision",
				"enum":        choices,
				"enumNames":   labels,
				"description": "Allow or deny this action",
			},
		},
		"required": []string{"decision"},
	})
	if err != nil {
		logging.Warn("MCP server: permission denied, the client could not be asked", "tool", req.ToolName, "action", req.Action, "error", err)
		return false
	}
	if res.Action != "accept" {
		return false
	}
	switch decision, _ := res.Content["decision"].(string); decision {
	case decisionAllowOnce:
		return true
	case decisionAllowSession:
		if !sessionGrantAllowed(req) {
			return true // offered only as once; treat a forged answer as once
		}
		p.mu.Lock()
		p.grants[key] = true
		p.mu.Unlock()
		return true
	}
	return false
}

func permissionPromptText(req permission.CreatePermissionRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Pando wants to run %s", req.ToolName)
	if req.Action != "" {
		fmt.Fprintf(&b, " (%s)", req.Action)
	}
	b.WriteString(".")
	if req.Description != "" {
		fmt.Fprintf(&b, "\n\n%s", req.Description)
	}
	if req.Path != "" {
		fmt.Fprintf(&b, "\nPath: %s", req.Path)
	}
	if req.Justification != "" {
		fmt.Fprintf(&b, "\nReason: %s", req.Justification)
	}
	if req.ForcePrompt || req.NeverAutoApprove {
		b.WriteString("\n\nThis action is flagged as dangerous.")
	}
	return b.String()
}

// serveUserInput answers ask_user_question for bound sessions through
// elicitation, and cancels the question when the client cannot be asked, so
// the tool never waits for an answer that cannot come. Questions of sessions
// with no MCP client are left alone.
func (p *mcpPermissionPolicy) serveUserInput(ctx context.Context, svc userinput.Service) {
	if p == nil || svc == nil {
		return
	}
	events := svc.Subscribe(ctx)
	go func() {
		for ev := range events {
			if ev.Type != pubsub.CreatedEvent {
				continue
			}
			req := ev.Payload
			peer := p.peer(req.SessionID)
			if peer == nil {
				continue
			}
			if p.instance && !peer.ElicitationDeclared() {
				continue // Pando's UI answers
			}
			go p.answerQuestion(svc, peer, req)
		}
	}()
}

func (p *mcpPermissionPolicy) answerQuestion(svc userinput.Service, peer mesnadaServer.Peer, req userinput.QuestionRequest) {
	if p.mode == mcpPermDeny {
		svc.Cancel(req.ID)
		return
	}
	props := map[string]any{}
	var required []string
	var b strings.Builder
	b.WriteString("Pando has a question for you.")
	for _, q := range req.Questions {
		fmt.Fprintf(&b, "\n\n%s", q.Question)
		var labels []string
		for _, o := range q.Options {
			labels = append(labels, o.Label)
			if o.Description != "" {
				fmt.Fprintf(&b, "\n- %s: %s", o.Label, o.Description)
			}
		}
		title := q.Header
		if title == "" {
			title = q.Question
		}
		field := map[string]any{"type": "string", "title": title}
		if len(labels) > 0 && !q.MultiSelect {
			field["enum"] = labels
		} else if len(labels) > 0 {
			field["description"] = "One or more of: " + strings.Join(labels, ", ") + " (comma separated)"
		}
		props[q.ID] = field
		props[q.ID+"_other"] = map[string]any{"type": "string", "title": title + " (other answer)"}
		required = append(required, q.ID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpElicitTimeout)
	defer cancel()
	res, err := peer.Elicit(ctx, b.String(), map[string]any{"type": "object", "properties": props, "required": required})
	if err != nil || res.Action != "accept" {
		svc.Cancel(req.ID)
		return
	}
	var answers []userinput.Answer
	for _, q := range req.Questions {
		a := userinput.Answer{QuestionID: q.ID}
		if v, ok := res.Content[q.ID].(string); ok && v != "" {
			for _, part := range strings.Split(v, ",") {
				if part = strings.TrimSpace(part); part != "" {
					a.Selected = append(a.Selected, part)
				}
			}
			if !q.MultiSelect && len(a.Selected) > 1 {
				a.Selected = []string{strings.TrimSpace(v)}
			}
		}
		if v, ok := res.Content[q.ID+"_other"].(string); ok {
			a.OtherText = v
		}
		answers = append(answers, a)
	}
	svc.Respond(req.ID, userinput.AskResponse{Answers: answers})
}
