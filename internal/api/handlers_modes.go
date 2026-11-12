package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/extensions"
)

// ModeItem is one operating mode as the picker shows it: a plain name and one
// sentence, never the model behind it.
type ModeItem struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

// ModesResponse is the body of GET /api/v1/modes.
type ModesResponse struct {
	// Available is true when an extension offers modes, which is when surfaces
	// show the mode picker in place of the model picker.
	Available bool       `json:"available"`
	Modes     []ModeItem `json:"modes"`
	// Default is the provider's default mode id.
	Default string `json:"default"`
	// UserDefault is the user's own Modes.Default preference ("" when unset).
	UserDefault string `json:"userDefault"`
	// Selected is the mode in force: the session's choice when sessionId was
	// given, otherwise the user default or provider default.
	Selected string `json:"selected"`
}

func buildModesResponse(r *http.Request, sessionID string) ModesResponse {
	modes, def := extensions.Modes(r.Context())
	resp := ModesResponse{Available: len(modes) > 0, Modes: []ModeItem{}, Default: def}
	for _, m := range modes {
		resp.Modes = append(resp.Modes, ModeItem{ID: m.ID, Label: m.Label, Description: m.Description})
	}
	if cfg := config.Get(); cfg != nil {
		resp.UserDefault = cfg.Modes.Default
	}
	resp.Selected = extensions.SessionMode(r.Context(), sessionID)
	return resp
}

// handleGetModes handles GET /api/v1/modes?sessionId=<id>.
func (s *Server) handleGetModes(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimSpace(r.URL.Query().Get("sessionId"))
	writeJSON(w, http.StatusOK, buildModesResponse(r, sessionID))
}

// handleSetSessionMode handles PUT /api/v1/modes/active with
// {"sessionId": "...", "mode": "..."}: the mode applies to that session only.
func (s *Server) handleSetSessionMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SessionID string `json:"sessionId"`
		Mode      string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	req.SessionID = strings.TrimSpace(req.SessionID)
	if req.SessionID == "" {
		writeError(w, http.StatusBadRequest, "'sessionId' field required")
		return
	}
	if !extensions.SetSessionMode(r.Context(), req.SessionID, req.Mode) {
		writeError(w, http.StatusBadRequest, "mode is not available")
		return
	}
	writeJSON(w, http.StatusOK, buildModesResponse(r, req.SessionID))
}

// handleSetDefaultMode handles PUT /api/v1/modes/default with {"mode": "..."}:
// the user's preferred mode for new sessions. An empty mode clears it.
func (s *Server) handleSetDefaultMode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body: "+err.Error())
		return
	}
	req.Mode = strings.TrimSpace(req.Mode)
	if req.Mode != "" {
		ok := false
		modes, _ := extensions.Modes(r.Context())
		for _, m := range modes {
			ok = ok || m.ID == req.Mode
		}
		if !ok {
			writeError(w, http.StatusBadRequest, "mode is not available")
			return
		}
	}
	if err := config.SetModesDefault(req.Mode); err != nil {
		writeConfigError(w, http.StatusBadRequest, "failed to save default mode: "+err.Error(), err)
		return
	}
	writeJSON(w, http.StatusOK, buildModesResponse(r, ""))
}
