// Package server implements the MCP server with HTTP Streamable and stdio transports.
package server

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/digiogithub/pando/internal/hostgate"
	llmtools "github.com/digiogithub/pando/internal/llm/tools"
	config "github.com/digiogithub/pando/internal/mesnada/config"
	"github.com/digiogithub/pando/internal/mesnada/depth"
	"github.com/digiogithub/pando/internal/mesnada/orchestrator"
	rag "github.com/digiogithub/pando/internal/rag"
	"github.com/digiogithub/pando/internal/sandbox/portguard"
)

const (
	jsonRPCVersion = "2.0"
	mcpVersion     = "2024-11-05"
)

// Server is the MCP HTTP Streamable and stdio server.
type Server struct {
	orchestrator *orchestrator.Orchestrator
	addr         string
	version      string
	commit       string
	httpServer   *http.Server
	sessions     map[string]*Session
	sessionMu    sync.RWMutex
	tools        map[string]ToolHandler
	// native holds the remembrances tools behind tools, before caching.
	native         map[string]llmtools.BaseTool
	useStdio       bool
	config         *config.Config
	token          string
	allowedOrigins []string

	uiOnce   sync.Once
	uiTpl    *template.Template
	uiTplErr error

	// ACP support
	acpHandler *ACPHandler

	// Remembrances support (optional)
	remembrances *rag.RemembrancesService
	pandoTools   []llmtools.BaseTool
	toolPolicy   func([]llmtools.BaseTool) []llmtools.BaseTool

	// binder ties MCP sessions to Pando sessions (nil: tools see the MCP
	// session id, the embedded-server behaviour).
	binder       SessionBinder
	stdioSession string
	compact      bool
}

// Session represents an MCP session.
type Session struct {
	ID        string
	CreatedAt time.Time
	// PandoSessionID is the Pando session this MCP session works in, once
	// bound (see SessionBinder).
	PandoSessionID string
	clientName     string
	elicit         elicitState
	bindMu         sync.Mutex
	events         chan []byte
	closed         bool
	mu             sync.Mutex
}

// JSONRPCRequest represents a JSON-RPC 2.0 request.
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      interface{}     `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JSONRPCResponse represents a JSON-RPC 2.0 response.
type JSONRPCResponse struct {
	JSONRPC string        `json:"jsonrpc"`
	ID      interface{}   `json:"id,omitempty"`
	Result  interface{}   `json:"result,omitempty"`
	Error   *JSONRPCError `json:"error,omitempty"`
}

// JSONRPCError represents a JSON-RPC 2.0 error.
type JSONRPCError struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data,omitempty"`
}

// ToolHandler handles a tool call.
type ToolHandler func(ctx context.Context, params json.RawMessage) (interface{}, error)

type nativeToolResult struct {
	Content  string
	Metadata string
	IsError  bool
}

// Config holds server configuration.
type Config struct {
	Addr         string
	Orchestrator *orchestrator.Orchestrator
	Version      string
	Commit       string
	UseStdio     bool
	AppConfig    *config.Config
	ACPHandler   *ACPHandler              // Optional ACP handler for remote connections
	Remembrances *rag.RemembrancesService // Optional remembrances service
	// ToolPolicy, when set, decides which of the server's tools are listed and
	// run, and may wrap or add some. PandoTools are expected to be under it
	// already.
	ToolPolicy func([]llmtools.BaseTool) []llmtools.BaseTool
	PandoTools []llmtools.BaseTool // Optional native Pando tools exposed as MCP tools

	// SessionBinder, when set, binds every MCP session to a Pando session
	// and records its tool calls there (pando mcp-server sets it).
	SessionBinder SessionBinder
	// StdioSessionID is the Pando session the stdio client attaches to
	// (pando mcp-server --session). Empty creates one.
	StdioSessionID string
	// HandlerOnly builds the server for MCPHandler only (another server
	// mounts it): no listener, no stdio, no UI routes.
	HandlerOnly bool
	// Compact serves search_tools/describe_tool/call_tool instead of the
	// whole catalog (see compact.go).
	Compact bool

	// Token is the bearer token required on "Authorization: Bearer <token>"
	// for every HTTP request except /health. Empty means the HTTP transport is
	// unauthenticated (existing embedded-server deployments that never set a
	// token keep their current behavior); the pando mcp-server command never
	// leaves this empty, generating one when none is configured (see
	// cmd/mcp_server.go).
	Token string

	// AllowedOrigins is the browser-origin CORS allow-list. An empty (or nil)
	// list is the safe default: no Access-Control-* headers are emitted and a
	// preflight OPTIONS is refused with 403, since loopback Go/CLI clients are
	// not browsers and send no Origin header at all. A configured origin still
	// has to authenticate with the bearer token: this list only decides which
	// pages are allowed to *attempt* a call, never a substitute for Token.
	AllowedOrigins []string
}

// New creates a new MCP server.
func New(cfg Config) *Server {
	s := &Server{
		orchestrator:   cfg.Orchestrator,
		addr:           cfg.Addr,
		version:        cfg.Version,
		commit:         cfg.Commit,
		sessions:       make(map[string]*Session),
		tools:          make(map[string]ToolHandler),
		native:         make(map[string]llmtools.BaseTool),
		useStdio:       cfg.UseStdio,
		config:         cfg.AppConfig,
		acpHandler:     cfg.ACPHandler,
		remembrances:   cfg.Remembrances,
		pandoTools:     cfg.PandoTools,
		toolPolicy:     cfg.ToolPolicy,
		token:          cfg.Token,
		allowedOrigins: cfg.AllowedOrigins,
		binder:         cfg.SessionBinder,
		stdioSession:   cfg.StdioSessionID,
		compact:        cfg.Compact,
	}

	s.registerTools()

	if !cfg.UseStdio && !cfg.HandlerOnly {
		mux := http.NewServeMux()
		mux.HandleFunc("/mcp", s.handleMCP)
		mux.HandleFunc("/mcp/sse", s.handleSSE)
		mux.HandleFunc("/health", s.handleHealth)
		mux.Handle("/", s.newGinEngine())

		// Register ACP endpoints if handler is provided
		if s.acpHandler != nil {
			s.acpHandler.RegisterRoutes(mux)
		}

		s.httpServer = &http.Server{
			Addr: cfg.Addr,
			// bearerMiddleware sits inside corsMiddleware: corsMiddleware answers
			// OPTIONS preflights itself (never calling next), so a browser
			// preflight is never subject to the bearer check, matching how
			// browsers never attach credentials to a preflight. bearerMiddleware
			// still gates every actual GET/POST/DELETE that reaches the mux.
			Handler:      s.corsMiddleware(s.browserGuard(s.bearerMiddleware(hostgate.Middleware(gateGuards, mux)))),
			ReadTimeout:  30 * time.Second,
			WriteTimeout: 0,
		}
	}

	return s
}

// gateGuards selects the routes a closed start-up gate refuses. It is an
// allowlist of what stays open, so a route added later is guarded: the health
// checks, the UI's own files and the MCP endpoint, which refuses each tool call
// itself so that a client can connect and learn why.
func gateGuards(r *http.Request) bool {
	switch p := r.URL.Path; p {
	case "/", "/ui", "/ui/", "/health", "/mcp", "/mcp/sse", "/mesnada/acp/health", "/api/version":
		return false
	default:
		return !strings.HasPrefix(p, "/ui/assets/")
	}
}

// corsMiddleware answers browser CORS according to s.allowedOrigins.
//
// The default (empty list) emits no Access-Control-* header at all and
// refuses a preflight OPTIONS with 403: loopback Go/CLI clients are not
// browsers, never send an Origin header, and need none of this. When the
// list is non-empty, a request's Origin is echoed back only on an exact
// match — never "*", and Access-Control-Allow-Credentials is never set, so
// the two are never combined. An allow-listed origin still has to
// authenticate with the bearer token (see bearerMiddleware): this is not a
// substitute for it.
func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := s.isAllowedOrigin(origin)

		if allowed {
			// Vary: Origin tells caches/proxies this response differs by
			// request Origin, since we echo it back instead of a fixed value.
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, Mcp-Session-Id, ACP-Session-Id, X-Pando-Delegation-Depth")
			w.Header().Set("Access-Control-Expose-Headers", "Mcp-Session-Id, ACP-Session-Id")
		}

		if r.Method == "OPTIONS" {
			if !allowed {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// isAllowedOrigin reports whether origin appears verbatim in s.allowedOrigins.
// An empty Origin header or an empty allow-list never matches: this is what
// keeps the default (no configured origins) refusing every browser request
// while still letting non-browser clients, which never send Origin, through
// to bearerMiddleware.
func (s *Server) isAllowedOrigin(origin string) bool {
	if origin == "" {
		return false
	}
	for _, allowed := range s.allowedOrigins {
		if allowed == origin {
			return true
		}
	}
	return false
}

// bearerAuthHeaderPrefix is the required prefix of the Authorization header
// value; RFC 6750 mandates the exact case "Bearer".
const bearerAuthHeaderPrefix = "Bearer "

// bearerMiddleware requires "Authorization: Bearer <token>" on every request
// except /health, which is a liveness probe with no data. The comparison is
// constant-time to avoid leaking the token through response-time timing.
//
// An empty s.token means no token is configured, in which case the transport
// is unauthenticated and every request passes through unchanged. This is
// deliberate: it is what lets a Server built without a Token (e.g. the
// embedded orchestrator server in internal/app/app.go, which this story does
// not touch) keep its current behavior unchanged. The `pando mcp-server`
// command, which this story does wire up, never leaves the token empty — see
// cmd/mcp_server.go's startup token resolution.
func (s *Server) bearerMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.token == "" || r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}

		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, bearerAuthHeaderPrefix) {
			s.writeUnauthorized(w)
			return
		}
		candidate := strings.TrimPrefix(auth, bearerAuthHeaderPrefix)

		// subtle.ConstantTimeCompare requires equal-length inputs to be
		// meaningful; a length mismatch alone reveals nothing an attacker
		// doesn't already know (token length is not secret), so short-circuiting
		// on it does not reintroduce a timing side-channel on the token's
		// content.
		if len(candidate) != len(s.token) || subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) != 1 {
			s.writeUnauthorized(w)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) writeUnauthorized(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
}

// Start starts the HTTP server or stdio loop.
func (s *Server) Start() error {
	if s.useStdio {
		return s.runStdio()
	}

	// Start ACP cleanup goroutine if handler is configured
	if s.acpHandler != nil {
		ctx := context.Background()
		s.acpHandler.StartCleanup(ctx)
		log.Printf("ACP transport enabled on /mesnada/acp")
	}

	log.Printf("MCP server starting on %s", s.addr)
	addr := s.httpServer.Addr
	if addr == "" {
		addr = ":http"
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	// Sandboxed commands must not reach the MCP/ACP HTTP server (it exposes
	// tools and task spawning outside the sandbox).
	return s.httpServer.Serve(portguard.Guard(ln, "mcp-http"))
}

// Shutdown gracefully shuts down the server.
func (s *Server) Shutdown(ctx context.Context) error {
	s.cleanupSessions()
	if s.useStdio {
		return nil
	}
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) runStdio() error {
	scanner := bufio.NewScanner(os.Stdin)
	// Tool arguments (a file to write, a patch) can be large.
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	out := stdioOut{mu: &sync.Mutex{}, enc: json.NewEncoder(os.Stdout)}

	session := &Session{
		ID:        "stdio",
		CreatedAt: time.Now(),
		events:    make(chan []byte, 100),
	}
	s.registerSessionResources(session.ID)
	defer s.cleanupSession(session)
	// stdout carries server-to-client requests (elicitation) for the whole
	// connection.
	session.pushOut(out)

	var calls sync.WaitGroup
	defer calls.Wait()

	for scanner.Scan() {
		line := append([]byte(nil), scanner.Bytes()...)
		if len(line) == 0 {
			continue
		}

		// A response to one of our requests (elicitation) goes to its waiter.
		if id, ok := isClientResponse(line); ok {
			session.deliver(id, line)
			continue
		}

		var req JSONRPCRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = out.send(&JSONRPCResponse{JSONRPC: jsonRPCVersion, Error: &JSONRPCError{Code: -32700, Message: "Parse error", Data: err.Error()}})
			continue
		}

		// tools/call runs on its own goroutine so this loop keeps reading the
		// client's answers to elicitation while the call waits for them. The
		// rest (initialize, tools/list...) stays in order.
		if req.Method == "tools/call" && req.ID != nil {
			calls.Add(1)
			go func(req JSONRPCRequest) {
				defer calls.Done()
				if response := s.handleRequest(context.Background(), session, &req); response != nil {
					if err := out.send(response); err != nil {
						log.Printf("Error encoding response: %v", err)
					}
				}
			}(req)
			continue
		}

		response := s.handleRequest(context.Background(), session, &req)
		if response == nil {
			// Notification: JSON-RPC mandates no reply on the wire.
			continue
		}
		if err := out.send(response); err != nil {
			log.Printf("Error encoding response: %v", err)
			return err
		}
	}

	if err := scanner.Err(); err != nil && err != io.EOF {
		return fmt.Errorf("error reading from stdin: %w", err)
	}

	return nil
}

func (s *Server) cleanupSessions() {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	for sessionID, session := range s.sessions {
		s.cleanupSession(session)
		delete(s.sessions, sessionID)
	}
}

func (s *Server) getOrCreateSession(sessionID string) *Session {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()

	session, exists := s.sessions[sessionID]
	if !exists {
		session = &Session{
			ID:        sessionID,
			CreatedAt: time.Now(),
			events:    make(chan []byte, 100),
		}
		s.sessions[sessionID] = session
		s.registerSessionResources(sessionID)
	}
	return session
}

func (s *Server) registerSessionResources(sessionID string) {
	llmtools.RegisterSessionCache(sessionID)
}

func (s *Server) cleanupSessionResources(sessionID string) {
	llmtools.UnregisterSessionCache(sessionID)
	llmtools.CloseBrowserSession(sessionID)
}

// cleanupSession releases what the MCP session held, including the browser
// opened under its bound Pando session id (tools see that id). The Pando
// session itself stays: it is the record of the work.
func (s *Server) cleanupSession(session *Session) {
	s.cleanupSessionResources(session.ID)
	if id := session.pandoSession(); id != "" {
		if id != session.ID {
			llmtools.CloseBrowserSession(id)
		}
		if s.binder != nil {
			s.binder.Release(id, session)
		}
	}
}

func (s *Server) writeStdioError(encoder *json.Encoder, id interface{}, code int, message, data string) {
	_ = encoder.Encode(&JSONRPCResponse{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Error: &JSONRPCError{
			Code:    code,
			Message: message,
			Data:    data,
		},
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	var stats interface{} = map[string]interface{}{}
	if s.orchestrator != nil {
		stats = s.orchestrator.GetStats()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status": "healthy",
		"stats":  stats,
	})
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	sessionID := r.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		sessionID = uuid.New().String()
	}

	session := s.getOrCreateSession(sessionID)

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, nil, -32700, "Parse error", err.Error())
		return
	}
	w.Header().Set("Mcp-Session-Id", sessionID)

	// The client's answer to an elicitation sent on an open tools/call stream.
	if id, ok := isClientResponse(body); ok {
		session.deliver(id, body)
		w.WriteHeader(http.StatusAccepted)
		return
	}

	var req JSONRPCRequest
	if err := json.Unmarshal(body, &req); err != nil {
		s.writeError(w, nil, -32700, "Parse error", err.Error())
		return
	}

	// An HTTP MCP client may declare its own delegation level (a subagent's MCP
	// connection) so spawns through these tools count one level deeper and the
	// nesting cap holds. Stdio clients carry it in PANDO_DELEGATION_DEPTH instead.
	ctx := r.Context()
	if level, ok := depth.Parse(r.Header.Get(depth.HeaderName)); ok {
		ctx = depth.WithContext(ctx, level)
	}
	ctx = withRequestedSession(ctx, strings.TrimSpace(r.Header.Get(PandoSessionHeader)))
	if v, ok := compactOverride(r); ok {
		ctx = context.WithValue(ctx, compactModeKey{}, v)
	}

	// A client that can be asked gets tools/call as an SSE stream, so an
	// elicitation can travel on it while the call waits for the answer.
	if req.Method == "tools/call" && req.ID != nil && session.elicitDeclared() && acceptsSSE(r) {
		if flusher, ok := w.(http.Flusher); ok {
			s.serveToolsCallSSE(ctx, w, flusher, session, &req)
			return
		}
	}

	response := s.handleRequest(ctx, session, &req)
	if id := session.pandoSession(); id != "" {
		w.Header().Set(PandoSessionHeader, id)
	}
	if response == nil {
		// Notification (e.g. notifications/initialized): acknowledge with a
		// bare 202 and no JSON-RPC body, as the Streamable HTTP spec requires.
		w.WriteHeader(http.StatusAccepted)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	sessionID := r.Header.Get("Mcp-Session-Id")
	if sessionID == "" {
		http.Error(w, "Missing Mcp-Session-Id header", http.StatusBadRequest)
		return
	}

	s.sessionMu.RLock()
	session, exists := s.sessions[sessionID]
	s.sessionMu.RUnlock()

	if !exists {
		http.Error(w, "Session not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE not supported", http.StatusInternalServerError)
		return
	}

	fmt.Fprintf(w, "event: connected\ndata: {\"sessionId\":\"%s\"}\n\n", sessionID)
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-session.events:
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
			flusher.Flush()
		}
	}
}

func (s *Server) handleRequest(ctx context.Context, session *Session, req *JSONRPCRequest) *JSONRPCResponse {
	// JSON-RPC 2.0 notifications carry no "id" and MUST never receive a
	// response. MCP clients send e.g. "notifications/initialized" right after
	// the initialize handshake; replying to it (even with an error) is a
	// protocol violation that strict clients treat as a fatal handshake
	// failure. Handle them as side-effect-only and return nil so callers emit
	// nothing (stdio) or a bare 202 Accepted (HTTP).
	if req.ID == nil {
		s.handleNotification(req)
		return nil
	}

	switch req.Method {
	case "initialize":
		return s.handleInitialize(ctx, session, req)
	case "tools/list":
		if s.compactFor(ctx) {
			return &JSONRPCResponse{JSONRPC: jsonRPCVersion, ID: req.ID, Result: map[string]interface{}{"tools": metaToolDefinitions()}}
		}
		return s.handleToolsList(req)
	case "tools/call":
		return s.handleToolsCall(ctx, session, req)
	case "ping":
		return s.handlePing(req)
	default:
		return &JSONRPCResponse{
			JSONRPC: jsonRPCVersion,
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    -32601,
				Message: "Method not found",
			},
		}
	}
}

// handleNotification processes a JSON-RPC notification (a request without an
// "id"). Notifications never produce a response; unknown ones are ignored
// silently as required by the MCP/JSON-RPC specs.
func (s *Server) handleNotification(req *JSONRPCRequest) {
	switch req.Method {
	case "notifications/initialized", "initialized":
		// Client finished initialization. Nothing to do for the stateless
		// tool server, but the notification must be accepted without a reply.
	case "notifications/cancelled":
		// Best-effort cancellation signal; the tool server has no long-lived
		// in-flight request bookkeeping to act on, so this is a no-op.
	default:
		// Ignore any other notification silently.
	}
}

func (s *Server) handleInitialize(ctx context.Context, session *Session, req *JSONRPCRequest) *JSONRPCResponse {
	version := s.version
	if version == "" {
		version = "1.0.0"
	}

	if session != nil {
		session.setCanElicit(clientCanElicit(req.Params))
	}
	if err := s.bindSession(ctx, session, clientNameFromInitialize(req.Params)); err != nil {
		return &JSONRPCResponse{
			JSONRPC: jsonRPCVersion,
			ID:      req.ID,
			Error:   &JSONRPCError{Code: -32602, Message: "Cannot bind Pando session", Data: err.Error()},
		}
	}

	result := map[string]interface{}{
		"protocolVersion": negotiateProtocolVersion(req.Params),
		"serverInfo": map[string]string{
			"name":    "pando",
			"version": version,
		},
		"capabilities": map[string]interface{}{
			"tools": map[string]interface{}{},
		},
	}
	if session != nil {
		if id := session.pandoSession(); id != "" {
			result["_meta"] = map[string]interface{}{"pando/sessionId": id}
		}
	}
	return &JSONRPCResponse{JSONRPC: jsonRPCVersion, ID: req.ID, Result: result}
}

// supportedProtocolVersions lists the MCP protocol revisions this server can
// speak. Per the MCP spec the server must echo the client's requested version
// when it supports it, otherwise fall back to a version it does support.
var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
}

// negotiateProtocolVersion echoes the client's requested protocolVersion when
// supported, falling back to the server default (mcpVersion) otherwise. Strict
// clients (e.g. Antigravity) reject a handshake whose negotiated version does
// not match a version they support, so blindly returning a fixed version can
// break newer clients.
func negotiateProtocolVersion(raw json.RawMessage) string {
	if len(raw) > 0 {
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := json.Unmarshal(raw, &p); err == nil && supportedProtocolVersions[p.ProtocolVersion] {
			return p.ProtocolVersion
		}
	}
	return mcpVersion
}

func (s *Server) handlePing(req *JSONRPCRequest) *JSONRPCResponse {
	return &JSONRPCResponse{
		JSONRPC: jsonRPCVersion,
		ID:      req.ID,
		Result:  map[string]interface{}{},
	}
}

func (s *Server) handleToolsList(req *JSONRPCRequest) *JSONRPCResponse {
	tools := s.getToolDefinitions()
	return &JSONRPCResponse{
		JSONRPC: jsonRPCVersion,
		ID:      req.ID,
		Result: map[string]interface{}{
			"tools": tools,
		},
	}
}

// toolErrorResponse is a tool result that reports err to the client's model.
func toolErrorResponse(id interface{}, err error) *JSONRPCResponse {
	return &JSONRPCResponse{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Result: map[string]interface{}{
			"content": []map[string]interface{}{
				{
					"type": "text",
					"text": fmt.Sprintf("Error: %s", err.Error()),
				},
			},
			"isError": true,
		},
	}
}

func (s *Server) handleToolsCall(ctx context.Context, session *Session, req *JSONRPCRequest) *JSONRPCResponse {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}

	if err := json.Unmarshal(req.Params, &params); err != nil {
		return &JSONRPCResponse{
			JSONRPC: jsonRPCVersion,
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    -32602,
				Message: "Invalid params",
				Data:    err.Error(),
			},
		}
	}

	if s.compactFor(ctx) {
		resp, name, args := s.handleMetaTool(req.ID, params.Name, params.Arguments)
		if resp != nil {
			return resp
		}
		params.Name, params.Arguments = name, args
	}

	handler, exists := s.toolHandler(params.Name)
	if !exists {
		return &JSONRPCResponse{
			JSONRPC: jsonRPCVersion,
			ID:      req.ID,
			Error: &JSONRPCError{
				Code:    -32602,
				Message: fmt.Sprintf("Unknown tool: %s", params.Name),
			},
		}
	}

	// A closed start-up gate refuses every tool, before a session is created.
	// Listing stays available so a client can connect and learn why.
	if err := hostgate.Check(ctx); err != nil {
		return toolErrorResponse(req.ID, err)
	}

	// A client that skipped initialize on this session still gets one.
	if err := s.bindSession(ctx, session, ""); err != nil {
		return &JSONRPCResponse{
			JSONRPC: jsonRPCVersion,
			ID:      req.ID,
			Error:   &JSONRPCError{Code: -32602, Message: "Cannot bind Pando session", Data: err.Error()},
		}
	}

	started := time.Now()
	// A gate that closes ends the call.
	ctx, releaseGate := hostgate.Context(ctx)
	defer releaseGate()
	toolCtx := s.withToolContext(ctx, session, req.ID)
	result, err := handler(toolCtx, params.Arguments)
	if refusal := hostgate.Refusal(ctx); refusal != nil {
		result, err = nil, refusal
	}
	s.recordToolCall(toolCtx, session, req.ID, params.Name, params.Arguments, started, result, err)
	if err != nil {
		return toolErrorResponse(req.ID, err)
	}

	if toolResult, ok := result.(nativeToolResult); ok {
		payload := map[string]interface{}{
			"content": []map[string]interface{}{
				{
					"type": "text",
					"text": toolResult.Content,
				},
			},
		}
		if toolResult.Metadata != "" {
			payload["structuredContent"] = map[string]interface{}{
				"metadata": toolResult.Metadata,
			}
		}
		if toolResult.IsError {
			payload["isError"] = true
		}
		return &JSONRPCResponse{
			JSONRPC: jsonRPCVersion,
			ID:      req.ID,
			Result:  payload,
		}
	}

	return &JSONRPCResponse{
		JSONRPC: jsonRPCVersion,
		ID:      req.ID,
		Result: map[string]interface{}{
			"content": []map[string]interface{}{
				{
					"type": "text",
					"text": llmtools.FormatStructuredData(result),
				},
			},
		},
	}
}

func (s *Server) withToolContext(ctx context.Context, session *Session, requestID interface{}) context.Context {
	if session == nil {
		return ctx
	}

	ctx = context.WithValue(ctx, llmtools.SessionIDContextKey, session.toolSessionID())
	messageID := ""
	if requestID != nil {
		messageID = fmt.Sprint(requestID)
	}
	if messageID == "" {
		messageID = fmt.Sprintf("mcp-%d", time.Now().UnixNano())
	}
	ctx = context.WithValue(ctx, llmtools.MessageIDContextKey, messageID)
	if cache, ok := llmtools.GetSessionCacheByID(session.ID); ok {
		ctx = context.WithValue(ctx, llmtools.SessionCacheContextKey, cache)
	}
	return ctx
}

func (s *Server) writeError(w http.ResponseWriter, id interface{}, code int, message, data string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(&JSONRPCResponse{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Error: &JSONRPCError{
			Code:    code,
			Message: message,
			Data:    data,
		},
	})
}

// SendEvent sends an event to a session.
func (s *Server) SendEvent(sessionID string, event interface{}) error {
	s.sessionMu.RLock()
	session, exists := s.sessions[sessionID]
	s.sessionMu.RUnlock()

	if !exists {
		return fmt.Errorf("session not found: %s", sessionID)
	}

	data, err := json.Marshal(event)
	if err != nil {
		return err
	}

	select {
	case session.events <- data:
		return nil
	default:
		return fmt.Errorf("event channel full")
	}
}
