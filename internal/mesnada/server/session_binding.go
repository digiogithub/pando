package server

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	llmtools "github.com/digiogithub/pando/internal/llm/tools"
)

// PandoSessionHeader lets an HTTP MCP client attach to an existing Pando
// session instead of getting a new one. The server echoes the bound session
// on every response under the same header.
const PandoSessionHeader = "X-Pando-Session"

// SessionBinder ties MCP sessions to Pando sessions (pando.db), so the tools
// that work per session (session_history, todo_write, skill, the read-before-
// edit guard...) have a real session to work in, and the calls show up in
// Pando's own UIs.
type SessionBinder interface {
	// Bind returns the Pando session for an MCP session. requested is the
	// session the client asked for (X-Pando-Session, or --session on stdio):
	// it must exist. Empty requested creates a new session for client.
	// peer is the client side, for asking its user (permissions,
	// ask_user_question); it stays valid until Release.
	Bind(ctx context.Context, requested, client string, peer Peer) (string, error)
	// Release is called when the MCP session that bound pandoSessionID with
	// peer ends.
	Release(pandoSessionID string, peer Peer)
	// Record stores one finished tool call in the Pando session.
	Record(ctx context.Context, pandoSessionID string, call ToolCallRecord)
}

// ToolCallRecord is one tools/call as Record receives it.
type ToolCallRecord struct {
	CallID   string
	Name     string
	Input    string
	Output   string
	Metadata string
	IsError  bool
	Started  time.Time
}

type requestedSessionKey struct{}

// withRequestedSession carries the session a client asked for until the
// first request binds it.
func withRequestedSession(ctx context.Context, id string) context.Context {
	if id == "" {
		return ctx
	}
	return context.WithValue(ctx, requestedSessionKey{}, id)
}

func requestedSession(ctx context.Context) string {
	id, _ := ctx.Value(requestedSessionKey{}).(string)
	return id
}

// clientNameFromInitialize reads clientInfo.name from initialize params.
func clientNameFromInitialize(raw json.RawMessage) string {
	var p struct {
		ClientInfo struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &p) == nil {
		return p.ClientInfo.Name
	}
	return ""
}

// bindSession binds session to a Pando session once. Without a binder it is
// a no-op and tools keep using the MCP session id, as before. A client that
// asks for a different Pando session than the one already bound is refused:
// switching sessions mid-connection would split its history.
func (s *Server) bindSession(ctx context.Context, session *Session, client string) error {
	if s.binder == nil || session == nil {
		return nil
	}
	requested := requestedSession(ctx)
	if requested == "" {
		requested = s.stdioSession
	}
	// bindMu serialises binding; mu only guards the fields, and is never
	// held while the binder runs (it may call back into the session as Peer).
	session.bindMu.Lock()
	defer session.bindMu.Unlock()

	session.mu.Lock()
	bound := session.PandoSessionID
	if client == "" {
		client = session.clientName
	}
	session.mu.Unlock()
	if bound != "" {
		if requested != "" && requested != bound {
			return fmt.Errorf("MCP session already bound to Pando session %s", bound)
		}
		return nil
	}

	id, err := s.binder.Bind(ctx, requested, client, session)
	if err != nil {
		return err
	}
	session.mu.Lock()
	session.PandoSessionID = id
	if client != "" {
		session.clientName = client
	}
	session.mu.Unlock()
	return nil
}

// toolSessionID is the session id tools see: the bound Pando session when
// there is one, the MCP session id otherwise.
func (session *Session) toolSessionID() string {
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.PandoSessionID != "" {
		return session.PandoSessionID
	}
	return session.ID
}

func (session *Session) pandoSession() string {
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.PandoSessionID
}

// recordToolCall stores a finished call in the bound Pando session. Calls on
// an unbound session (no binder) are not recorded.
func (s *Server) recordToolCall(ctx context.Context, session *Session, reqID interface{}, name string, args json.RawMessage, started time.Time, result interface{}, callErr error) {
	if s.binder == nil || session == nil {
		return
	}
	pandoID := session.pandoSession()
	if pandoID == "" {
		return
	}
	rec := ToolCallRecord{
		CallID:  fmt.Sprintf("mcp-%v-%d", reqID, started.UnixNano()),
		Name:    name,
		Input:   string(args),
		Started: started,
	}
	switch r := result.(type) {
	case nativeToolResult:
		rec.Output, rec.Metadata, rec.IsError = r.Content, r.Metadata, r.IsError
	case nil:
	default:
		rec.Output = llmtools.FormatStructuredData(r)
	}
	if callErr != nil {
		rec.Output, rec.IsError = "Error: "+callErr.Error(), true
	}
	// The record must outlive a cancelled HTTP request context.
	s.binder.Record(context.WithoutCancel(ctx), pandoID, rec)
}
