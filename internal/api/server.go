package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/agui"
	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/design/preview"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/project"
	"github.com/digiogithub/pando/internal/pubsub"
	"github.com/digiogithub/pando/internal/sandbox/portguard"
	"github.com/digiogithub/pando/pkg/extension"
)

type ServerConfig struct {
	Host    string
	Port    int
	Version string
	DB      *sql.DB
	// Querier overrides the db.Querier passed to app.New. When non-nil it is
	// used instead of db.New(cfg.DB). Secondary instances supply a DBProxy here
	// so all writes are forwarded to the primary via ZMQ RPC.
	Querier          db.Querier
	CWD              string
	StaticFS         fs.FS
	OpenUI           bool
	UIBaseURL        string
	TLSCertFile      string
	TLSKeyFile       string
	StartupMode      string
	ParentInstanceID string
	ProjectID        string
	ProjectName      string
	PublicBasePath   string
	// APIToken, when set, is used as the API token instead of a generated one.
	// A project child receives it from its parent so only the parent knows it.
	APIToken            string
	WebChildTLSCertFile string
	WebChildTLSKeyFile  string
	WebChildTLSDataDir  string

	// MCPHandler, when set, builds the in-instance MCP tool host served at
	// MCPPath (see cmd/mcp_server_instance.go). It runs once, on the first
	// MCP request, with this server's app.
	MCPHandler func(*app.App) http.Handler

	// IPC identity fields populated by Bootstrap so the /api/ipc/status
	// endpoint can report them without re-reading the lock file.
	InstanceID string
	Role       string
	PubPort    int
	RPCPort    int
}

type Server struct {
	httpServer *http.Server
	app        *app.App
	// gateState, when set, replaces the host's start-up gate state. Only tests
	// set it; see gateMiddleware.
	gateState func() extension.GateState
	config    ServerConfig
	token     string
	// frames is the separate-origin listener that serves project tabs, with
	// its tickets and cookie secret (see project_frames.go). Nil in tests that
	// build a Server by hand.
	frames         *projectFrames
	staticFS       fs.FS
	staticHandler  http.Handler
	projectManager projectManagerAPI
	// projectWebProxyLookup lets tests inject a fake child transport/target
	// without constructing a full app.ProjectManager.
	projectWebProxyLookup func(projectID string) (baseURL, apiToken string, transport http.RoundTripper, ok bool)
	bgRunner              *BackgroundSessionManager
	// unregisterResume removes the server from the resumed-run owners (see
	// registerResumeHandler) when it shuts down.
	unregisterResume func()
	// agui is the AG-UI protocol adapter (CopilotKit and other Generative-UI
	// frontends). It is nil unless [AGUI] Enabled is set. It runs its own agent
	// instances and its own permission service, so it shares nothing with the
	// handlers above beyond the process — see internal/agui/doc.go.
	agui *agui.Runtime
	// aguiPath is the route prefix owned by that adapter, excluded from the
	// server-wide CORS and token middleware so the adapter can enforce its own
	// stricter policy. It is empty when the adapter runs on its own listener,
	// because then it owns no path on this server at all.
	aguiPath string
	// aguiListener is set instead of aguiPath when [AGUI] Port is configured:
	// the adapter then serves itself, and this server merely owns its lifetime.
	aguiListener *agui.Listener
	// seededSessions tracks which sessions have already had the auto-approve
	// config default applied, so a user toggle is not overridden on later prompts.
	seededSessions sync.Map

	// bindMu guards the live bind host and the rebind handshake below. The bind
	// host changes at runtime when the external-access toggle is flipped, and it
	// is read by the basic-auth gate on every request.
	bindMu sync.RWMutex
	// bindHost is the address the active listener is bound to.
	bindHost string
	// initialHost is the host the process was started with. Turning external
	// access off returns to it.
	initialHost string
	// rebinding is set while SetExternalAccess is swapping listeners, so the
	// Serve loop in Start knows a closed listener is not a shutdown.
	rebinding bool
	// rebindCh hands the freshly bound listener to the Serve loop. A nil value
	// means the rebind failed and the previous listener could not be restored.
	rebindCh chan net.Listener
	// preview serves design artifacts under /preview/. It is mounted at startup;
	// previewAccess decides whether requests may use it.
	preview *preview.Server
	// activeListener is the listener Serve is currently accepting on. Rebind
	// closes it directly: http.Server.Close would also mark the server as shut
	// down, which would end the Serve loop for good.
	activeListener net.Listener
}

type projectManagerAPI interface {
	Runtime(projectID, path string) (running, external bool, pid int)
	DelegationInfo(projectID string) (inflight int, spawned, running bool)
	List(ctx context.Context) ([]project.Project, error)
	Register(ctx context.Context, name, path string) (*project.Project, error)
	Unregister(ctx context.Context, projectID string) error
	Activate(ctx context.Context, projectID string) error
	Deactivate(ctx context.Context) error
	CompleteInit(ctx context.Context, projectID string) error
	ActiveProject(ctx context.Context) (*project.Project, error)
	StopReport(ctx context.Context, projectID string) (cancelled int, err error)
	Rename(ctx context.Context, projectID, newName string) error
	Subscribe(ctx context.Context) <-chan pubsub.Event[project.ManagerEvent]
	OpenWeb(ctx context.Context, projectID string) (project.WebInstanceSnapshot, error)
	CloseWeb(ctx context.Context, projectID string) error
	WebInstance(projectID string) (project.WebInstanceSnapshot, bool)
	WebInstances() []project.WebInstanceSnapshot
	WebProxyTarget(projectID string) (baseURL, apiToken string, transport http.RoundTripper, ok bool)
}

type liveProjectManager struct {
	manager *project.Manager
}

func (m liveProjectManager) Runtime(projectID, path string) (bool, bool, int) {
	return m.manager.Runtime(projectID, path)
}

func (m liveProjectManager) DelegationInfo(projectID string) (int, bool, bool) {
	return m.manager.DelegationInfo(projectID)
}

func (m liveProjectManager) List(ctx context.Context) ([]project.Project, error) {
	return m.manager.List(ctx)
}

func (m liveProjectManager) Register(ctx context.Context, name, path string) (*project.Project, error) {
	return m.manager.Register(ctx, name, path)
}

func (m liveProjectManager) Unregister(ctx context.Context, projectID string) error {
	return m.manager.Unregister(ctx, projectID)
}

func (m liveProjectManager) Activate(ctx context.Context, projectID string) error {
	return m.manager.Activate(ctx, projectID)
}

func (m liveProjectManager) Deactivate(ctx context.Context) error {
	return m.manager.Deactivate(ctx)
}

func (m liveProjectManager) CompleteInit(ctx context.Context, projectID string) error {
	return m.manager.CompleteInit(ctx, projectID)
}

func (m liveProjectManager) ActiveProject(ctx context.Context) (*project.Project, error) {
	return m.manager.ActiveProject(ctx)
}

func (m liveProjectManager) StopReport(ctx context.Context, projectID string) (int, error) {
	return m.manager.StopReport(ctx, projectID)
}

func (m liveProjectManager) Rename(ctx context.Context, projectID, newName string) error {
	return m.manager.Rename(ctx, projectID, newName)
}

func (m liveProjectManager) Subscribe(ctx context.Context) <-chan pubsub.Event[project.ManagerEvent] {
	return m.manager.Subscribe(ctx)
}

func (m liveProjectManager) OpenWeb(ctx context.Context, projectID string) (project.WebInstanceSnapshot, error) {
	inst, err := m.manager.OpenWeb(ctx, projectID)
	if err != nil {
		return project.WebInstanceSnapshot{}, err
	}
	return inst.Snapshot(), nil
}

func (m liveProjectManager) CloseWeb(ctx context.Context, projectID string) error {
	return m.manager.CloseWeb(ctx, projectID)
}

func (m liveProjectManager) WebInstance(projectID string) (project.WebInstanceSnapshot, bool) {
	inst, ok := m.manager.WebInstance(projectID)
	if !ok || inst == nil {
		return project.WebInstanceSnapshot{}, false
	}
	return inst.Snapshot(), true
}

func (m liveProjectManager) WebInstances() []project.WebInstanceSnapshot {
	instances := m.manager.WebInstances()
	out := make([]project.WebInstanceSnapshot, 0, len(instances))
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		out = append(out, inst.Snapshot())
	}
	return out
}

func (m liveProjectManager) WebProxyTarget(projectID string) (string, string, http.RoundTripper, bool) {
	inst, ok := m.manager.WebInstance(projectID)
	if !ok || inst == nil {
		return "", "", nil, false
	}
	baseURL := strings.TrimSpace(inst.BaseURL())
	apiToken := strings.TrimSpace(inst.APIToken())
	if baseURL == "" || apiToken == "" {
		return "", "", nil, false
	}
	return baseURL, apiToken, m.manager.WebTransport(), true
}

func (s *Server) projectManagerAPI() projectManagerAPI {
	if s.projectManager != nil {
		return s.projectManager
	}
	if s.app == nil || s.app.ProjectManager == nil {
		return nil
	}
	return liveProjectManager{manager: s.app.ProjectManager}
}

func (s *Server) projectService() project.Service {
	if s.app == nil {
		return nil
	}
	return s.app.Projects
}

func NewServer(ctx context.Context, cfg ServerConfig) (*Server, error) {
	appOpts := app.AppOptions{
		DBQuerier:             cfg.Querier,
		IPCFollower:           cfg.Role == "secondary",
		StartupMode:           cfg.StartupMode,
		ChildParentInstanceID: cfg.ParentInstanceID,
		InstanceID:            cfg.InstanceID,
		WebChildTLSCertFile:   cfg.WebChildTLSCertFile,
		WebChildTLSKeyFile:    cfg.WebChildTLSKeyFile,
		WebChildTLSDataDir:    cfg.WebChildTLSDataDir,
	}
	application, err := app.New(ctx, cfg.DB, appOpts)
	if err != nil {
		return nil, err
	}

	// Tool permissions are governed per-session ("auto mode" toggle). The default
	// state is seeded from Permissions.AutoApproveTools when a session is used
	// (see getOrCreateSession); we no longer auto-approve globally so the Web UI
	// can prompt for permission just like the TUI.

	token := strings.TrimSpace(cfg.APIToken)
	if token == "" {
		var err error
		if token, err = generateToken(); err != nil {
			return nil, err
		}
	}
	frames, err := newProjectFrames()
	if err != nil {
		return nil, err
	}

	s := &Server{
		app:    application,
		config: cfg,
		token:  token,

		frames:      frames,
		staticFS:    cfg.StaticFS,
		bgRunner:    NewBackgroundSessionManager(),
		bindHost:    cfg.Host,
		initialHost: cfg.Host,
		rebindCh:    make(chan net.Listener, 1),
	}

	// Extensions may add asset subtrees, shadow individual core files, or
	// replace the frontend outright. Composing here means every path that
	// serves an asset — the precompressed lookup, the SPA fallback, the file
	// server — sees the same tree, and a standard build gets core's FS back
	// unchanged.
	if s.staticFS != nil && application != nil {
		s.staticFS = extensions.Frontend(application.Extensions, s.staticFS)
	}
	if s.staticFS != nil {
		s.staticHandler = http.FileServer(http.FS(s.staticFS))
	} else if application != nil {
		// Headless: no WebUI, but the panel manifest still points here.
		s.staticFS = extensions.Assets(application.Extensions)
	}

	s.setupAGUI()
	s.setupPreview()
	s.registerResumeHandler()

	mux := http.NewServeMux()
	s.registerRoutes(mux)
	s.registerMCPEndpoint(mux)

	// Extension middleware wraps the routes but sits *inside* core's own auth
	// and CORS: an extension must be able to add SSO or audit logging, never to
	// weaken the token check that protects the API.
	var routed http.Handler = mux
	if s.app != nil {
		routed = extensions.WrapHTTP(s.app.Extensions, routed)
	}
	// A closed start-up gate refuses the guarded routes. It wraps the extension
	// middleware, so even a route an extension adds is behind it, and it sits
	// inside the auth middleware so an unauthenticated caller still gets 401.
	routed = s.gateMiddleware(routed)

	handler := s.corsMiddleware(s.basicAuthMiddleware(s.authMiddleware(routed)))
	if s.staticHandler != nil {
		handler = s.corsMiddleware(s.uiHandler(s.basicAuthMiddleware(s.authMiddleware(routed))))
	} else if s.staticFS != nil {
		handler = s.corsMiddleware(s.extensionAssetHandler(s.basicAuthMiddleware(s.authMiddleware(routed))))
	}

	s.httpServer = &http.Server{
		Addr:         fmt.Sprintf("%s:%d", cfg.Host, cfg.Port),
		Handler:      handler,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0,
	}

	return s, nil
}

// setupAGUI builds the AG-UI adapter when it is enabled in config. It mirrors
// the dependency set app.go passes to the coder agent, minus the permission and
// user-input services: the adapter creates its own so a browser run can never
// raise a prompt on a desktop surface.
//
// A failure here is never fatal — the rest of the API server must keep working.
func (s *Server) setupAGUI() {
	cfg := config.Get()
	if cfg == nil || !cfg.AGUI.Enabled {
		return
	}

	aguiCfg := agui.ConfigFromApp(cfg.AGUI)

	runtime, err := agui.New(agui.Deps{
		Sessions:     s.app.Sessions,
		Messages:     s.app.Messages,
		History:      s.app.History,
		Skills:       s.app.SkillManager,
		Gateway:      s.app.MCPGateway,
		Orchestrator: s.app.MesnadaOrchestrator,
		Remembrances: s.app.Remembrances,
		LSP:          s.app,
		DB:           s.config.DB,
		Token:        s.token,
	}, aguiCfg)
	if err != nil {
		logging.Error("Failed to start the AG-UI adapter", err)
		return
	}

	s.agui = runtime

	// A configured port moves the adapter off this server entirely, so a browser
	// origin allowed to reach AG-UI cannot reach the Web-UI API. The routes are
	// then NOT registered on the main mux, and aguiPath stays empty so the
	// middleware exclusions do not open a hole for a path nothing serves.
	if aguiCfg.Port > 0 {
		listener, lerr := runtime.StartListener(agui.ListenerOptions{
			Host:     cfg.AGUI.Host,
			CertFile: s.config.TLSCertFile,
			KeyFile:  s.config.TLSKeyFile,
		})
		if lerr != nil {
			// Falling back to the shared mux would silently widen the surface the
			// operator asked to isolate, so the adapter is dropped instead.
			logging.Error("AG-UI dedicated listener failed to start; the adapter is disabled", lerr)
			runtime.Close()
			s.agui = nil
			return
		}
		s.aguiListener = listener
		return
	}

	s.aguiPath = strings.TrimSuffix(aguiCfg.Path, "/")
}

// isAGUIPath reports whether a request belongs to the AG-UI adapter, which
// enforces its own authentication and CORS policy.
func (s *Server) isAGUIPath(urlPath string) bool {
	if s.agui == nil || s.aguiPath == "" {
		return false
	}
	return urlPath == s.aguiPath || strings.HasPrefix(urlPath, s.aguiPath+"/")
}

// Start binds the listener and serves until shutdown. The listener can be
// swapped underneath the loop by SetExternalAccess, which closes the current one
// and hands over a replacement bound to a different host; Serve returning
// because of that swap is not an error.
func (s *Server) Start() error {
	listener, err := s.newListener(s.BindHost())
	if err != nil {
		return err
	}
	// Project tabs load from the frame listener. Without it they cannot open,
	// but the rest of the server is unaffected.
	if err := s.startFrameListener(s.BindHost()); err != nil {
		logging.Error("Project frame listener failed to start; project tabs are unavailable", "error", err)
	}

	for {
		s.bindMu.Lock()
		s.activeListener = listener
		s.bindMu.Unlock()

		err = s.httpServer.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			return err
		}

		s.bindMu.RLock()
		swapping := s.rebinding
		s.bindMu.RUnlock()
		if !swapping {
			return err
		}

		next := <-s.rebindCh
		if next == nil {
			return err
		}
		listener = next
	}
}

// newListener binds host:port, wrapped in TLS when the server is configured for
// it. ServeTLS is not used because the Serve loop above owns the listener.
func (s *Server) newListener(host string) (net.Listener, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(s.config.Port))
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	// Sandboxed commands must not reach the API: it hands out its token to
	// loopback callers and can turn the sandbox off. Closing the listener (a
	// rebind, shutdown) drops the registration.
	listener = portguard.Guard(listener, "api")
	if !s.IsTLS() {
		return listener, nil
	}

	cert, err := tls.LoadX509KeyPair(s.config.TLSCertFile, s.config.TLSKeyFile)
	if err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("failed to load TLS key pair: %w", err)
	}
	return tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}}), nil
}

// BindHost returns the host the server is currently listening on. It falls back
// to the configured host so a Server built without NewServer (tests) still
// reports the right bind.
func (s *Server) BindHost() string {
	s.bindMu.RLock()
	defer s.bindMu.RUnlock()
	if s.bindHost == "" {
		return s.config.Host
	}
	return s.bindHost
}

// InitialHost returns the host the process was started with.
func (s *Server) InitialHost() string {
	s.bindMu.RLock()
	defer s.bindMu.RUnlock()
	if s.initialHost == "" {
		return s.config.Host
	}
	return s.initialHost
}

// Rebind moves the listener to another host without dropping the process. The
// old listener must be closed before the new one is bound: 0.0.0.0 and
// 127.0.0.1 collide on the same port. On failure the previous host is restored
// when it can still be bound, and the error is returned either way.
func (s *Server) Rebind(host string) error {
	s.bindMu.Lock()
	current := s.bindHost
	if current == host {
		s.bindMu.Unlock()
		return nil
	}
	s.rebinding = true
	s.bindMu.Unlock()

	defer func() {
		s.bindMu.Lock()
		s.rebinding = false
		s.bindMu.Unlock()
	}()

	// Closing the listener makes Serve return; the loop in Start then waits on
	// rebindCh, which every path below must feed exactly once.
	s.bindMu.RLock()
	active := s.activeListener
	s.bindMu.RUnlock()
	if active == nil {
		return fmt.Errorf("server is not listening yet")
	}
	if err := active.Close(); err != nil {
		return fmt.Errorf("failed to release %s: %w", current, err)
	}

	listener, err := s.newListener(host)
	if err != nil {
		restored, restoreErr := s.newListener(current)
		if restoreErr != nil {
			s.rebindCh <- nil
			return fmt.Errorf("failed to bind %s (%w) and failed to restore %s: %v", host, err, current, restoreErr)
		}
		s.rebindCh <- restored
		return fmt.Errorf("failed to bind %s: %w", host, err)
	}

	s.bindMu.Lock()
	s.bindHost = host
	s.bindMu.Unlock()
	s.rebindCh <- listener

	// The frame listener follows the bind host, so it is reachable exactly
	// where the WebUI is.
	if s.frames.Port() != 0 {
		if err := s.rebindFrameListener(host, current); err != nil {
			logging.Error("Project frame listener did not follow the rebind", "host", host, "error", err)
		}
	}
	return nil
}

// IsTLS reports whether the server is configured to use TLS.
func (s *Server) IsTLS() bool {
	return s.config.TLSCertFile != "" && s.config.TLSKeyFile != ""
}

// PandoApp returns the underlying app.App instance.
// This is used by serve/app/desktop commands to set up the IPC bus after
// the server is created.
func (s *Server) PandoApp() *app.App {
	return s.app
}

func (s *Server) Shutdown(ctx context.Context) error {
	if s.unregisterResume != nil {
		s.unregisterResume()
	}
	if s.aguiListener != nil {
		if err := s.aguiListener.Shutdown(ctx); err != nil {
			logging.Debug("AG-UI listener shutdown", "error", err)
		}
	}
	if s.agui != nil {
		s.agui.Close()
	}
	s.closeFrameListener()

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		s.app.Shutdown()
	}()

	serverErr := s.httpServer.Shutdown(ctx)
	select {
	case <-shutdownDone:
	case <-ctx.Done():
		if serverErr == nil {
			serverErr = ctx.Err()
		}
	}

	return serverErr
}

func (s *Server) GetToken() string {
	return s.token
}

func generateToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("failed to generate api token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The AG-UI adapter drives a code-executing agent from a browser, so it
		// answers a pinned origin allow-list instead of the wildcard used by the
		// Web-UI routes. Let it write its own headers.
		if s.isAGUIPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		// The token endpoint is never cross-origin readable: the Web UI asks for
		// its token from its own origin, and a wildcard here let any page on the
		// web read the credential that opens every other route (ALCH-T-0117).
		if r.URL.Path == TokenPath {
			next.ServeHTTP(w, r)
			return
		}

		// Project frames run untrusted content on the frame origin. It gets no
		// CORS grant at all, so it can neither preflight a call nor read an
		// answer, with or without credentials.
		if s.isFrameOrigin(r.Header.Get("Origin")) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "frame_origin_forbidden"})
			return
		}

		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Pando-Token, X-Pando-Client, Authorization")
		w.Header().Set("Access-Control-Expose-Headers", "X-Pando-Token")

		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// hasValidToken reports whether the request carries this server's API token,
// either in the X-Pando-Token header or as a ?token= query parameter (the only
// option for EventSource streams).
func (s *Server) hasValidToken(r *http.Request) bool {
	token := r.Header.Get("X-Pando-Token")
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	// MCP clients send the standard "Authorization: Bearer <token>"; it is
	// accepted on the MCP endpoint only.
	if token == "" && r.URL.Path == MCPPath {
		if auth := r.Header.Get("Authorization"); len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
			token = strings.TrimSpace(auth[7:])
		}
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) == 1
}

// TokenPath is the endpoint that hands a caller this server's API token. It is
// how the Web UI turns a basic-auth login into the session credential every
// other call (including SSE streams, which cannot set a header) then carries.
const TokenPath = "/api/v1/token"

// tokenEndpointAuthenticated reports whether a request for the API token has
// already been authenticated by something other than the token itself.
//
// Two cases, and only two:
//
//   - A loopback bind. The server is reachable only from this machine, where
//     the token is already readable from the user's own state directory, so a
//     gate here would protect nothing and would break the local Web UI.
//   - Basic auth is enforced for this request, which means the request reached
//     this middleware through basicAuthMiddleware and presented credentials.
//
// Anything else is an exposed server with no credential configured, where
// handing the API token to whoever asks gives the network every other /api/
// path. Such a server must be given a [Server.BasicAuth] user before it can
// mint tokens.
func (s *Server) tokenEndpointAuthenticated(r *http.Request) bool {
	return isLoopbackHost(s.BindHost()) || s.basicAuthEnforced(r)
}

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == TokenPath {
			// A project child's token is minted by its parent: no caller may
			// obtain it from the child, loopback or not.
			if s.isProjectChildMode() {
				if !s.hasValidToken(r) {
					http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			if s.tokenEndpointAuthenticated(r) {
				// Authenticated by the bind or by basic auth is not enough
				// against a browser: it must not be a cross-site or rebound
				// request (see token_guard.go).
				if ok, code := s.tokenRequestBrowserSafe(r); !ok {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": code})
					return
				}
				next.ServeHTTP(w, r)
				return
			}
			// An exposed server with no configured credential: a caller that
			// already holds the token may still ask (that is how a client
			// refreshes), and everybody else is told what is missing rather
			// than being handed the keys.
			if !s.hasValidToken(r) {
				http.Error(w, `{"error":"unauthorized","reason":"this server is not bound to loopback and has no [Server.BasicAuth] user configured, so it cannot hand out its API token"}`,
					http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/health" || !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}

		// AG-UI clients authenticate with `Authorization: Bearer <token>`, which
		// this middleware does not understand; the adapter validates the same
		// token itself (see agui.Runtime.authorize).
		if s.isAGUIPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		// No cookie authenticates the parent API: project frames load from the
		// frame listener (project_frames.go), which has its own session.
		if !s.hasValidToken(r) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func (s *Server) uiHandler(apiHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /preview belongs to the design server, not to the SPA: without this
		// the static fallback below would answer it with index.html.
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/health" || strings.HasPrefix(r.URL.Path, preview.Prefix) {
			apiHandler.ServeHTTP(w, r)
			return
		}

		if s.serveStaticAsset(w, r) {
			return
		}

		route := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if route == "." {
			route = ""
		}
		if route != "" {
			if _, err := fs.Stat(s.staticFS, route); err == nil {
				s.staticHandler.ServeHTTP(w, r)
				return
			}
		}

		s.serveIndexHTML(w, r)
	})
}

// extensionAssetHandler serves the extension assets of a headless server. They
// are as public as they are with the WebUI: a browser imports a panel module
// without the API token. Every other path keeps its headless behaviour.
func (s *Server) extensionAssetHandler(apiHandler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(path.Clean(r.URL.Path), "/"+extensions.AssetPrefix+"/") &&
			(r.Method == http.MethodGet || r.Method == http.MethodHead) && s.serveStaticAsset(w, r) {
			return
		}
		apiHandler.ServeHTTP(w, r)
	})
}

func (s *Server) serveStaticAsset(w http.ResponseWriter, r *http.Request) bool {
	if s.staticFS == nil {
		return false
	}

	cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if cleanPath == "." || cleanPath == "" {
		return false
	}

	encoding, assetPath := s.resolveEncodedAsset(cleanPath, r.Header.Get("Accept-Encoding"))
	if assetPath == "" {
		return false
	}

	content, err := fs.ReadFile(s.staticFS, assetPath)
	if err != nil {
		return false
	}

	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
		w.Header().Set("Vary", "Accept-Encoding")
	}
	if contentType := mime.TypeByExtension(path.Ext(cleanPath)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}

	// Vite emits content-hashed bundles under assets/ — their filename changes
	// whenever their content does, so they are safe to cache forever. Everything
	// else (service worker scripts, manifest, icons) must stay revalidated so a
	// freshly updated binary is never shadowed by a stale WebView HTTP cache,
	// which would prevent the service worker from picking up the new version.
	if strings.HasPrefix(cleanPath, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}

	http.ServeContent(w, r, cleanPath, time.Time{}, bytes.NewReader(content))
	return true
}

func (s *Server) serveIndexHTML(w http.ResponseWriter, r *http.Request) {
	encoding := ""
	assetPath := "index.html"
	if strings.TrimSpace(s.config.PublicBasePath) == "" {
		encoding, assetPath = s.resolveEncodedAsset("index.html", r.Header.Get("Accept-Encoding"))
	}
	if assetPath == "" {
		http.NotFound(w, r)
		return
	}

	content, err := fs.ReadFile(s.staticFS, assetPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	if encoding == "" {
		content = s.InjectRuntimeConfig(content)
	}
	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
		w.Header().Set("Vary", "Accept-Encoding")
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// index.html is the SPA/PWA entry point and references the current hashed
	// bundles; it must always be revalidated so an updated binary is picked up
	// immediately instead of serving a cached document that points at old assets.
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(content))
}

func (s *Server) resolveEncodedAsset(name, acceptEncoding string) (string, string) {
	if s.staticFS == nil {
		return "", ""
	}

	if strings.Contains(acceptEncoding, "br") {
		if _, err := fs.Stat(s.staticFS, name+".br"); err == nil {
			return "br", name + ".br"
		}
	}
	if strings.Contains(acceptEncoding, "gzip") {
		if _, err := fs.Stat(s.staticFS, name+".gz"); err == nil {
			return "gzip", name + ".gz"
		}
	}
	if _, err := fs.Stat(s.staticFS, name); err == nil {
		return "", name
	}
	return "", ""
}

func (s *Server) InjectRuntimeConfig(page []byte) []byte {
	script := s.runtimeConfigScript()
	if script == "" && strings.TrimSpace(s.config.PublicBasePath) == "" {
		return page
	}

	content := string(page)
	if basePath := strings.TrimSpace(s.config.PublicBasePath); basePath != "" {
		escaped := html.EscapeString(basePath)
		content = strings.Replace(content, `<base href="/" />`, `<base href="`+escaped+`/" />`, 1)
		content = strings.Replace(content, `<base href="/">`, `<base href="`+escaped+`/">`, 1)
	}
	if script == "" {
		return []byte(content)
	}
	if strings.Contains(content, "<head>") {
		return []byte(strings.Replace(content, "<head>", "<head>"+script, 1))
	}
	return append([]byte(script), []byte(content)...)
}

func (s *Server) runtimeConfigScript() string {
	apiBase := strings.TrimSpace(s.config.UIBaseURL)
	routerBase := ""
	if basePath := strings.TrimSpace(s.config.PublicBasePath); basePath != "" {
		apiBase = basePath
		routerBase = basePath
	}
	if apiBase == "" && routerBase == "" {
		return ""
	}

	var b strings.Builder
	b.WriteString("<script>")
	if apiBase != "" {
		b.WriteString("window.__PANDO_API_BASE__=")
		b.WriteString(mustMarshalRuntimeString(apiBase))
		b.WriteString(";")
	}
	if routerBase != "" {
		b.WriteString("window.__PANDO_ROUTER_BASENAME__=")
		b.WriteString(mustMarshalRuntimeString(routerBase))
		b.WriteString(";")
	}
	b.WriteString("</script>")
	return b.String()
}

func mustMarshalRuntimeString(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("marshal runtime config string: %v", err))
	}
	return string(encoded)
}
