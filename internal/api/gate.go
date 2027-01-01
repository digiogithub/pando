package api

import (
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/hostgate"
	"github.com/digiogithub/pando/pkg/extension"
)

// gateOpenPrefixes are the API paths that stay available while a start-up gate
// is closed: what a frontend needs to show the gate and what the extension
// needs to open it. Everything else under /api/ is refused. It is an allowlist
// on purpose: the API also exposes routes that run tools, read files, open
// terminals and call models, and a denylist would let the next route added
// bypass the gate by default.
var gateOpenPrefixes = []string{
	TokenPath,
	"/api/v1/version",
	"/api/v1/gate/",
	"/api/v1/config/ui-policy",
	"/api/v1/config/events",
	"/api/v1/extensions/ui",
	"/api/v1/extensions/host",
	// The extension's own routes: the step that opens the gate runs here.
	"/api/ext/",
}

// gateOpenPath reports whether a path is served while the gate is closed.
// Anything outside /api/ (the WebUI's own files, /health) is never guarded.
func gateOpenPath(path string) bool {
	if !strings.HasPrefix(path, "/api/") {
		return true
	}
	for _, p := range gateOpenPrefixes {
		if path == p || strings.HasPrefix(path, p) && (strings.HasSuffix(p, "/") || strings.HasPrefix(path[len(p):], "/")) {
			return true
		}
	}
	return false
}

// gateMiddleware refuses the guarded API routes while a start-up gate is
// closed. The status is 403, never 401: the WebUI treats a 401 as an expired
// API token, wipes it and reloads, which would loop for as long as the gate is
// closed. The body names the reason so a frontend can show the gate instead of
// an error. With no gate registered the check is one atomic load.
func (s *Server) gateMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !gateOpenPath(r.URL.Path) {
			if st := s.currentGate(); !st.Ready {
				writeJSON(w, http.StatusForbidden, gateRefusal{Error: "startup_gate_closed", GateState: st})
				return
			}
			// What is already open ends when the gate closes: streams, commands
			// and terminals.
			ctx, release := hostgate.Context(r.Context())
			defer release()
			r = r.WithContext(ctx)
		}
		next.ServeHTTP(w, r)
	})
}

// currentGate is the gate state this server enforces. It is the host's merged
// state unless a test replaced it.
func (s *Server) currentGate() extension.GateState {
	if s.gateState != nil {
		return s.gateState()
	}
	return extensions.CurrentGate()
}

// gateRefusal is the body of a refusal: the error code plus the gate state.
type gateRefusal struct {
	Error string `json:"error"`
	extension.GateState
}

// handleGateStatus answers GET /api/v1/gate/status with the current gate
// state. It is open while the gate is closed, and it is how a frontend learns
// that it is.
func (s *Server) handleGateStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.currentGate())
}
