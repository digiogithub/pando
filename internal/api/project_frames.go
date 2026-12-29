package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/sandbox/portguard"
)

// Project frames on a separate origin (PANDO-US-0116).
//
// A project tab in the WebUI is an iframe showing a project child's own UI. If
// that iframe shared the parent's origin, any script running in it (a design
// preview, an extension panel, a hostile file of the project) could reach
// window.parent, read the parent's API token from localStorage and drive every
// project through the parent API. So the parent serves project frames from a
// second listener, the "frame listener", on its own port: a different port is
// a different origin, and the browser's same-origin policy keeps the frame out
// of the parent's DOM, storage and credentials.
//
// Layout: one frame listener per parent, one path per project,
// https://<host>:<framePort>/p/{id}/… -> child. Children are isolated from the
// parent, not from each other: they share the frame origin, so a script in one
// child can request another child's /p/{id}/ paths with that child's cookie.
// That is the documented trade-off of a shared frame port; per-project ports
// would need one listener per open tab, each with its own lifecycle, rebind and
// certificate acceptance in a plain browser.
//
// Authentication. The frame origin never sees the parent API token. The WebUI
// asks the parent API (with its token) for a ticket: random, single use, valid
// for frameTicketTTL, bound to one project id. The iframe loads
// /p/{id}/?ticket=…; the frame listener redeems the ticket, sets an HttpOnly,
// SameSite=Strict cookie scoped to /p/{id}/ and redirects to the clean URL. The
// cookie is an HMAC over the project id and the parent origin with a per-server
// secret, so it is bound to that project and dies with the process. Requests it
// alone authenticates follow the same rules as before: plain reads are free,
// writes and websocket upgrades need a same-origin proof.
//
// The child's token stays on the server: the proxy swaps it in for every
// request, exactly like the parent-origin proxy under /api/v1/projects/{id}/web/,
// which is kept for header-authenticated API clients (the native desktop
// shell) and no longer accepts any cookie.

const (
	// frameTicketTTL is how long a ticket may wait before the iframe redeems
	// it. The WebUI mints one right before it mounts the frame.
	frameTicketTTL = 30 * time.Second
	// maxFrameTickets bounds the outstanding tickets: minting more drops the
	// oldest one.
	maxFrameTickets = 256
	// projectFrameCookieName is the cookie that authenticates a frame. Each
	// project gets its own, scoped by Path to /p/{id}/.
	projectFrameCookieName = "pando_frame"
	// projectFramePathPrefix is where the frame listener mounts project
	// children; it is also the child's PANDO_PUBLIC_BASE.
	projectFramePathPrefix = "/p/"
	// frameListenerOwner is the portguard owner of the frame listener.
	frameListenerOwner = "project-frames"
)

// projectFrameIDPattern is the set of project ids the frame listener serves. It
// matches the PANDO_PUBLIC_BASE pattern the child accepts.
var projectFrameIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

var errFrameListenerDown = errors.New("project frame listener is not running")

type frameTicket struct {
	projectID    string
	parentOrigin string
	expires      time.Time
}

// projectFrames holds the frame listener and its credentials.
type projectFrames struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time

	mu      sync.Mutex
	tickets map[string]frameTicket

	lmu      sync.Mutex
	server   *http.Server
	listener net.Listener
	port     int
	tls      bool
}

func newProjectFrames() (*projectFrames, error) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("failed to generate frame secret: %w", err)
	}
	return &projectFrames{
		secret:  secret,
		ttl:     frameTicketTTL,
		now:     time.Now,
		tickets: map[string]frameTicket{},
	}, nil
}

// mint issues a ticket for one project, to be redeemed once by the frame
// listener before it expires.
func (f *projectFrames) mint(projectID, parentOrigin string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("failed to generate frame ticket: %w", err)
	}
	ticket := hex.EncodeToString(raw)

	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	for key, t := range f.tickets {
		if !now.Before(t.expires) {
			delete(f.tickets, key)
		}
	}
	for len(f.tickets) >= maxFrameTickets {
		oldestKey := ""
		var oldest time.Time
		for key, t := range f.tickets {
			if oldestKey == "" || t.expires.Before(oldest) {
				oldestKey, oldest = key, t.expires
			}
		}
		delete(f.tickets, oldestKey)
	}
	f.tickets[ticket] = frameTicket{projectID: projectID, parentOrigin: parentOrigin, expires: now.Add(f.ttl)}
	return ticket, nil
}

// redeem consumes a ticket. Any attempt burns it, so a ticket presented for the
// wrong project cannot be retried for the right one.
func (f *projectFrames) redeem(ticket, projectID string) (parentOrigin string, ok bool) {
	if ticket == "" {
		return "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	t, found := f.tickets[ticket]
	if !found {
		return "", false
	}
	delete(f.tickets, ticket)
	if !f.now().Before(t.expires) || subtle.ConstantTimeCompare([]byte(t.projectID), []byte(projectID)) != 1 {
		return "", false
	}
	return t.parentOrigin, true
}

func (f *projectFrames) mac(projectID, parentOrigin string) []byte {
	h := hmac.New(sha256.New, f.secret)
	h.Write([]byte(projectID))
	h.Write([]byte{0})
	h.Write([]byte(parentOrigin))
	return h.Sum(nil)
}

// cookieValue is "<base64url(parent origin)>.<hex(hmac)>". The parent origin
// rides along so every frame response can name the one page allowed to embed
// it; the MAC binds it, and the cookie, to the project.
func (f *projectFrames) cookieValue(projectID, parentOrigin string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(parentOrigin)) + "." + hex.EncodeToString(f.mac(projectID, parentOrigin))
}

// session validates the frame cookie of a request for projectID and returns
// the parent origin it was issued for.
func (f *projectFrames) session(r *http.Request, projectID string) (string, bool) {
	for _, c := range r.Cookies() {
		if c.Name != projectFrameCookieName {
			continue
		}
		encodedOrigin, encodedMAC, found := strings.Cut(c.Value, ".")
		if !found {
			continue
		}
		origin, err := base64.RawURLEncoding.DecodeString(encodedOrigin)
		if err != nil {
			continue
		}
		mac, err := hex.DecodeString(encodedMAC)
		if err != nil {
			continue
		}
		if hmac.Equal(mac, f.mac(projectID, string(origin))) {
			return string(origin), true
		}
	}
	return "", false
}

// Port returns the port the frame listener is bound to, or 0 when it is down.
func (f *projectFrames) Port() int {
	port, _ := f.endpoint()
	return port
}

// endpoint returns the frame listener's port (0 when it is down) and whether
// it speaks TLS.
func (f *projectFrames) endpoint() (int, bool) {
	if f == nil {
		return 0, false
	}
	f.lmu.Lock()
	defer f.lmu.Unlock()
	if f.listener == nil {
		return 0, false
	}
	return f.port, f.tls
}

// framesEnabled reports whether this server runs a frame listener: every
// instance except a project child, which is itself what the frames show.
func (s *Server) framesEnabled() bool {
	return s.frames != nil && !s.isProjectChildMode()
}

// newFrameListener binds the frame port on host, registered in portguard so
// sandboxed commands cannot reach it, and wrapped in the main listener's TLS.
func (s *Server) newFrameListener(host string, port int) (net.Listener, int, error) {
	raw, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, 0, err
	}
	bound := port
	if addr, ok := raw.Addr().(*net.TCPAddr); ok {
		bound = addr.Port
	}
	listener := portguard.Guard(raw, frameListenerOwner)
	if !s.IsTLS() {
		return listener, bound, nil
	}
	cert, err := tls.LoadX509KeyPair(s.config.TLSCertFile, s.config.TLSKeyFile)
	if err != nil {
		_ = listener.Close()
		return nil, 0, fmt.Errorf("failed to load TLS key pair: %w", err)
	}
	return tls.NewListener(listener, &tls.Config{Certificates: []tls.Certificate{cert}}), bound, nil
}

// startFrameListener opens the frame listener on host (an ephemeral port).
func (s *Server) startFrameListener(host string) error {
	if !s.framesEnabled() {
		return nil
	}
	listener, port, err := s.newFrameListener(host, 0)
	if err != nil {
		return err
	}
	f := s.frames
	f.lmu.Lock()
	defer f.lmu.Unlock()
	if f.server == nil {
		f.server = &http.Server{
			Handler:           s.frameHandler(),
			ReadHeaderTimeout: 30 * time.Second,
		}
	}
	f.listener, f.port, f.tls = listener, port, s.IsTLS()
	go serveFrames(f.server, listener)
	logging.Debug("project frames: listener started", "host", host, "port", port)
	return nil
}

func serveFrames(server *http.Server, listener net.Listener) {
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		logging.Debug("project frames: listener stopped", "error", err)
	}
}

// rebindFrameListener follows the main listener to another host. It keeps the
// port when it can, so a frame URL handed out before the switch stays valid,
// and falls back to a fresh port, then to the previous host.
func (s *Server) rebindFrameListener(host, previousHost string) error {
	if !s.framesEnabled() {
		return nil
	}
	f := s.frames
	f.lmu.Lock()
	defer f.lmu.Unlock()
	if f.server == nil || f.listener == nil {
		return errFrameListenerDown
	}
	port := f.port
	_ = f.listener.Close()
	f.listener = nil

	listener, bound, err := s.newFrameListener(host, port)
	if err != nil {
		listener, bound, err = s.newFrameListener(host, 0)
	}
	if err != nil {
		restored, restoredPort, restoreErr := s.newFrameListener(previousHost, port)
		if restoreErr != nil {
			return fmt.Errorf("failed to bind the frame listener on %s (%w) and to restore it on %s: %v", host, err, previousHost, restoreErr)
		}
		f.listener, f.port = restored, restoredPort
		go serveFrames(f.server, restored)
		return fmt.Errorf("failed to bind the frame listener on %s: %w", host, err)
	}
	f.listener, f.port = listener, bound
	go serveFrames(f.server, listener)
	return nil
}

// closeFrameListener stops the frame listener and releases its port. Frames
// are proxies of live children, so open streams are cut rather than drained.
func (s *Server) closeFrameListener() {
	if s.frames == nil {
		return
	}
	f := s.frames
	f.lmu.Lock()
	defer f.lmu.Unlock()
	if f.server != nil {
		_ = f.server.Close()
	}
	if f.listener != nil {
		_ = f.listener.Close()
	}
	f.listener = nil
	f.port = 0
}

// frameHandler is the whole frame listener: a health probe and the project
// mounts. Nothing else of the parent is reachable from the frame origin.
func (s *Server) frameHandler() http.Handler {
	mux := http.NewServeMux()
	// The WebUI probes this with a no-cors fetch to tell a refused certificate
	// or a closed port from a slow child. It says nothing about the server.
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/p/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !projectFrameIDPattern.MatchString(r.PathValue("id")) {
			http.NotFound(w, r)
			return
		}
		s.handleProjectWebRedirect(w, r)
	})
	mux.HandleFunc("/p/{id}/", s.handleProjectFrame)
	return mux
}

// projectFramePrefix is the mount of a project on the frame listener.
func projectFramePrefix(projectID string) string {
	return projectFramePathPrefix + projectID
}

// handleProjectFrame authenticates a frame request and proxies it to the child.
func (s *Server) handleProjectFrame(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !projectFrameIDPattern.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	prefix := projectFramePrefix(id)
	f := s.frames

	if ticket := r.URL.Query().Get("ticket"); ticket != "" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method_not_allowed"})
			return
		}
		parentOrigin, ok := f.redeem(ticket, id)
		if ok {
			http.SetCookie(w, &http.Cookie{
				Name:     projectFrameCookieName,
				Value:    f.cookieValue(id, parentOrigin),
				Path:     prefix + "/",
				HttpOnly: true,
				Secure:   r.TLS != nil,
				SameSite: http.SameSiteStrictMode,
			})
		} else if _, hasSession := f.session(r, id); !hasSession {
			// A frame reloaded with its spent ticket still holds its cookie;
			// anything else presenting a spent, expired or foreign ticket is
			// refused.
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_frame_ticket"})
			return
		}
		// Drop the ticket from the address bar, history and Referer.
		query := r.URL.Query()
		query.Del("ticket")
		target := r.URL.EscapedPath()
		if encoded := query.Encode(); encoded != "" {
			target += "?" + encoded
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}

	parentOrigin, ok := f.session(r, id)
	if !ok {
		// The frame session stands in for basic auth exactly like the API
		// token does on the main listener: it is only minted through the
		// parent API, which is behind basic auth when the server is exposed.
		// No WWW-Authenticate challenge: a native prompt inside an iframe
		// cannot recover the session.
		if s.frameBasicAuthEnforced() {
			writeError(w, http.StatusUnauthorized, "basic_auth_required")
			return
		}
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	// Authenticated by the ambient cookie alone: anything but a plain read
	// must prove it was issued by the frame origin itself.
	if !cookieRequestAllowed(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross_origin_forbidden"})
		return
	}

	s.serveProjectWebProxy(w, r, id, projectWebProxyOptions{
		prefix:       prefix,
		frame:        true,
		parentOrigin: parentOrigin,
	})
}

// frameBasicAuthEnforced mirrors basicAuthEnforced for the frame listener,
// which follows the main listener's bind host.
func (s *Server) frameBasicAuthEnforced() bool {
	if isLoopbackHost(s.BindHost()) {
		return false
	}
	cfg := config.Get()
	return cfg != nil && cfg.Server.BasicAuth.Enabled && len(cfg.Server.BasicAuth.Users) > 0
}

// requestOrigin is the origin of the page that called the parent API: the
// Origin header when the browser sent one, else the address the request was
// made to.
func requestOrigin(r *http.Request) string {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if u, err := url.Parse(origin); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Path == "" {
			return u.Scheme + "://" + u.Host
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// frameOrigin is the origin of the frame listener as reached by the caller:
// the host name it used for the parent, the frame port.
func (s *Server) frameOrigin(r *http.Request) (string, bool) {
	port, useTLS := s.frames.endpoint()
	if port == 0 {
		return "", false
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		host = "127.0.0.1"
	}
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(port)), true
}

// projectFrameURL returns the frame address of a project for the caller, with
// a fresh ticket when withTicket is set.
func (s *Server) projectFrameURL(r *http.Request, projectID string, withTicket bool) (frameOrigin, webURL string, err error) {
	if !s.framesEnabled() {
		return "", "", errFrameListenerDown
	}
	origin, ok := s.frameOrigin(r)
	if !ok {
		return "", "", errFrameListenerDown
	}
	webURL = origin + projectFramePrefix(projectID) + "/"
	if withTicket {
		ticket, err := s.frames.mint(projectID, requestOrigin(r))
		if err != nil {
			return "", "", err
		}
		webURL += "?ticket=" + ticket
	}
	return origin, webURL, nil
}

// isFrameOrigin reports whether origin (an Origin header) is the frame
// listener: any host name on the frame port.
func (s *Server) isFrameOrigin(origin string) bool {
	port := s.frames.Port()
	if port == 0 || origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	p := u.Port()
	if p == "" {
		switch u.Scheme {
		case "https":
			p = "443"
		case "http":
			p = "80"
		}
	}
	return p == strconv.Itoa(port)
}

// handleProjectWebTicket handles POST /api/v1/projects/{id}/web/ticket: a fresh
// frame URL for a project whose WebUI child is open.
func (s *Server) handleProjectWebTicket(w http.ResponseWriter, r *http.Request) {
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}
	id := r.PathValue("id")
	if !projectFrameIDPattern.MatchString(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "project_web_not_open"})
		return
	}
	if mgr := s.projectManagerAPI(); mgr != nil {
		if _, ok := mgr.WebInstance(id); !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "project_web_not_open"})
			return
		}
	} else if s.projectWebProxyLookup == nil {
		writeError(w, http.StatusServiceUnavailable, "project manager not available")
		return
	}
	origin, webURL, err := s.projectFrameURL(r, id, true)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "project_frames_unavailable"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"project_id":   id,
		"web_url":      webURL,
		"frame_origin": origin,
		"expires_in":   int(s.frames.ttl / time.Second),
	})
}
