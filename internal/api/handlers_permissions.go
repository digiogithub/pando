package api

import (
	"encoding/json"
	"net/http"

	"github.com/digiogithub/pando/internal/permission"
)

// permissionRespondRequest is the body of POST /api/v1/permissions/respond.
type permissionRespondRequest struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionId"`
	// Action is one of "allow", "allow_session" or "deny".
	Action string `json:"action"`
}

// handlePermissionRespond resolves a pending tool permission request that was
// surfaced to the Web UI via a permission_request SSE event.
func (s *Server) handlePermissionRespond(w http.ResponseWriter, r *http.Request) {
	var req permissionRespondRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.ID == "" {
		writeError(w, http.StatusBadRequest, "id is required")
		return
	}

	// Reconstruct the full request from the pending set so allow_session can
	// persist tool/action/path. Fall back to a minimal request if not found
	// (the channel response only needs the ID).
	perm := permission.PermissionRequest{ID: req.ID, SessionID: req.SessionID}
	for _, p := range s.app.Permissions.PendingRequests(req.SessionID) {
		if p.ID == req.ID {
			perm = p
			break
		}
	}

	switch req.Action {
	case "allow":
		s.app.Permissions.Grant(perm)
	case "allow_session":
		s.app.Permissions.GrantPersistant(perm)
	case "deny":
		s.app.Permissions.Deny(perm)
	default:
		writeError(w, http.StatusBadRequest, "action must be one of allow, allow_session, deny")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type autoApproveResponse struct {
	SessionID string `json:"sessionId"`
	Enabled   bool   `json:"enabled"`
	// ExplicitApproval reports that dangerous commands (requests flagged
	// require_explicit_approval) still prompt while Enabled is true. It is
	// always present, so a client can tell a server that supports it from an
	// older one that ignored the field.
	ExplicitApproval bool `json:"explicitApproval"`
}

func (s *Server) autoApproveState(sessionID string) autoApproveResponse {
	return autoApproveResponse{
		SessionID:        sessionID,
		Enabled:          s.app.Permissions.IsAutoApproveSession(sessionID),
		ExplicitApproval: s.app.Permissions.IsExplicitApprovalSession(sessionID),
	}
}

// handleGetAutoApprove reports whether a session is currently in auto-approve
// mode and whether dangerous commands are excluded from it.
func (s *Server) handleGetAutoApprove(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}
	writeJSON(w, http.StatusOK, s.autoApproveState(sessionID))
}

// handleSetAutoApprove toggles per-session auto-approve ("auto mode"). The
// optional explicitApproval field keeps dangerous commands prompting while
// auto-approve is on; when omitted the session's current value is unchanged.
// Both states live in memory only.
func (s *Server) handleSetAutoApprove(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}
	var body struct {
		Enabled          bool  `json:"enabled"`
		ExplicitApproval *bool `json:"explicitApproval"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	// Mark as seeded so the config default never overrides this explicit choice.
	s.seededSessions.Store(sessionID, true)
	// Auto-approve goes off before, and on after, the explicit-approval change,
	// so a concurrent request never sees auto-approve without the requested floor.
	if !body.Enabled {
		s.app.Permissions.RemoveAutoApproveSession(sessionID)
	}
	if body.ExplicitApproval != nil {
		if *body.ExplicitApproval {
			s.app.Permissions.RequireExplicitApprovalSession(sessionID)
		} else {
			s.app.Permissions.RemoveExplicitApprovalSession(sessionID)
		}
	}
	if body.Enabled {
		s.app.Permissions.AutoApproveSession(sessionID)
	}
	writeJSON(w, http.StatusOK, s.autoApproveState(sessionID))
}
