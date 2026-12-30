package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

// Server-to-client requests (MCP elicitation).
//
// A tools/call can need an answer from the person behind the client: a
// permission prompt or ask_user_question. MCP carries that as an
// "elicitation/create" request from the server, sent while the tool call is
// still open, and answered by the client with a JSON-RPC response:
//   - stdio: written on stdout like any message; the read loop routes the
//     response back (tools/call runs on its own goroutine so the loop keeps
//     reading);
//   - HTTP: the tools/call POST is answered with an SSE stream instead of a
//     JSON body, the request travels on that stream, and the client POSTs its
//     response to /mcp.
// Only clients that declared the "elicitation" capability at initialize are
// asked; for the rest Elicit fails at once with ErrCannotElicit.

// ErrCannotElicit is returned when the client cannot be asked: it did not
// declare elicitation, or no open channel can carry the request.
var ErrCannotElicit = errors.New("MCP client cannot be asked (no elicitation support)")

// Peer is the client side of an MCP session, as SessionBinder sees it.
type Peer interface {
	// CanElicit reports whether the client can be asked right now: it
	// declared elicitation and a channel is open (over HTTP, only while one
	// of its tools/call streams is).
	CanElicit() bool
	// ElicitationDeclared reports whether the client declared elicitation
	// at initialize, whatever the channel state.
	ElicitationDeclared() bool
	// Elicit asks the person behind the client. It blocks until the answer,
	// ctx's end, or ErrCannotElicit.
	Elicit(ctx context.Context, message string, schema map[string]any) (ElicitResult, error)
}

// ElicitResult is the client's answer: Action is "accept", "decline" or
// "cancel"; Content holds the form values on "accept".
type ElicitResult struct {
	Action  string         `json:"action"`
	Content map[string]any `json:"content,omitempty"`
}

// outbound is a channel that can carry a message to the client.
type outbound interface {
	send(msg any) error
}

type stdioOut struct {
	mu  *sync.Mutex
	enc *json.Encoder
}

func (o stdioOut) send(msg any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.enc.Encode(msg)
}

// sseOut writes JSON-RPC messages as SSE events on an open tools/call
// response.
type sseOut struct {
	mu sync.Mutex
	w  io.Writer
	f  http.Flusher
}

func (o *sseOut) send(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, err := fmt.Fprintf(o.w, "event: message\ndata: %s\n\n", data); err != nil {
		return err
	}
	o.f.Flush()
	return nil
}

// elicitState is the per-session part of elicitation.
type elicitState struct {
	canElicit bool
	outs      []outbound
	pending   map[string]chan json.RawMessage
	seq       int64
}

func (session *Session) CanElicit() bool {
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.elicit.canElicit && len(session.elicit.outs) > 0
}

func (session *Session) setCanElicit(v bool) {
	session.mu.Lock()
	session.elicit.canElicit = v
	session.mu.Unlock()
}

// pushOut makes out the channel for requests until popOut. The latest open
// channel wins: it belongs to the call that is waiting.
func (session *Session) pushOut(out outbound) {
	session.mu.Lock()
	session.elicit.outs = append(session.elicit.outs, out)
	session.mu.Unlock()
}

func (session *Session) popOut(out outbound) {
	session.mu.Lock()
	defer session.mu.Unlock()
	outs := session.elicit.outs
	for i := len(outs) - 1; i >= 0; i-- {
		if outs[i] == out {
			session.elicit.outs = append(outs[:i], outs[i+1:]...)
			return
		}
	}
}

// deliver hands a client response to the Elicit call waiting for it. It
// reports whether one was waiting.
func (session *Session) deliver(id string, raw json.RawMessage) bool {
	session.mu.Lock()
	ch, ok := session.elicit.pending[id]
	if ok {
		delete(session.elicit.pending, id)
	}
	session.mu.Unlock()
	if ok {
		ch <- raw
	}
	return ok
}

func (session *Session) Elicit(ctx context.Context, message string, schema map[string]any) (ElicitResult, error) {
	session.mu.Lock()
	if !session.elicit.canElicit || len(session.elicit.outs) == 0 {
		session.mu.Unlock()
		return ElicitResult{}, ErrCannotElicit
	}
	out := session.elicit.outs[len(session.elicit.outs)-1]
	session.elicit.seq++
	id := fmt.Sprintf("pando-elicit-%d", session.elicit.seq)
	ch := make(chan json.RawMessage, 1)
	if session.elicit.pending == nil {
		session.elicit.pending = map[string]chan json.RawMessage{}
	}
	session.elicit.pending[id] = ch
	session.mu.Unlock()

	drop := func() {
		session.mu.Lock()
		delete(session.elicit.pending, id)
		session.mu.Unlock()
	}

	req := map[string]any{
		"jsonrpc": jsonRPCVersion,
		"id":      id,
		"method":  "elicitation/create",
		"params":  map[string]any{"message": message, "requestedSchema": schema},
	}
	if err := out.send(req); err != nil {
		drop()
		return ElicitResult{}, fmt.Errorf("send elicitation: %w", err)
	}

	select {
	case raw := <-ch:
		var resp struct {
			Result *ElicitResult `json:"result"`
			Error  *JSONRPCError `json:"error"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return ElicitResult{}, fmt.Errorf("elicitation response: %w", err)
		}
		if resp.Error != nil {
			return ElicitResult{}, fmt.Errorf("elicitation refused by client: %s", resp.Error.Message)
		}
		if resp.Result == nil {
			return ElicitResult{}, errors.New("elicitation response without result")
		}
		return *resp.Result, nil
	case <-ctx.Done():
		drop()
		return ElicitResult{}, ctx.Err()
	}
}

// clientCanElicit reads capabilities.elicitation from initialize params.
func clientCanElicit(raw json.RawMessage) bool {
	var p struct {
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil {
		return false
	}
	v, ok := p.Capabilities["elicitation"]
	return ok && string(v) != "null"
}

// isClientResponse reports whether a message is a JSON-RPC response (no
// method, an id, and a result or an error) rather than a request.
func isClientResponse(raw json.RawMessage) (string, bool) {
	var m struct {
		ID     any             `json:"id"`
		Method string          `json:"method"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &m) != nil || m.Method != "" || m.ID == nil {
		return "", false
	}
	if len(m.Result) == 0 && len(m.Error) == 0 {
		return "", false
	}
	return fmt.Sprint(m.ID), true
}

func acceptsSSE(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

func (session *Session) ElicitationDeclared() bool { return session.elicitDeclared() }

func (session *Session) elicitDeclared() bool {
	session.mu.Lock()
	defer session.mu.Unlock()
	return session.elicit.canElicit
}

// serveToolsCallSSE answers one tools/call as an SSE stream: elicitation
// requests raised during the call, then the call's response.
func (s *Server) serveToolsCallSSE(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, session *Session, req *JSONRPCRequest) {
	// Bind first so the Pando session header goes out with the stream.
	if err := s.bindSession(ctx, session, ""); err == nil {
		if id := session.pandoSession(); id != "" {
			w.Header().Set(PandoSessionHeader, id)
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	out := &sseOut{w: w, f: flusher}
	session.pushOut(out)
	defer session.popOut(out)

	if response := s.handleRequest(ctx, session, req); response != nil {
		_ = out.send(response)
	}
}

// MCPHandler serves the MCP endpoint (POST JSON-RPC, SSE answers for
// tools/call) for mounting in another server, which handles authentication.
func (s *Server) MCPHandler() http.Handler {
	return http.HandlerFunc(s.handleMCP)
}
