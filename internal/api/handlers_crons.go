package api

import (
	"net/http"
	"time"

	"github.com/digiogithub/pando/internal/sessioncron"
)

// cronJobResponse is the JSON shape of one session cron job.
type cronJobResponse struct {
	ID          string `json:"id"`
	Schedule    string `json:"schedule"`
	Cron        string `json:"cron,omitempty"`
	Prompt      string `json:"prompt"`
	Recurring   bool   `json:"recurring"`
	Reason      string `json:"reason,omitempty"`
	CreatedAt   string `json:"created_at"`
	NextFire    string `json:"next_fire"`
	LastFiredAt string `json:"last_fired_at,omitempty"`
	ExpiresAt   string `json:"expires_at,omitempty"`
}

func toCronJobResponse(j sessioncron.Job) cronJobResponse {
	f := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format(time.RFC3339)
	}
	return cronJobResponse{
		ID: j.ID, Schedule: j.Schedule, Cron: j.Cron, Prompt: j.Prompt, Recurring: j.Recurring,
		Reason: j.Reason, CreatedAt: f(j.CreatedAt), NextFire: f(j.NextFire),
		LastFiredAt: f(j.LastFiredAt), ExpiresAt: f(j.ExpiresAt),
	}
}

// sessionCronService is the scheduler of the running app, or nil when the
// feature is disabled.
func (s *Server) sessionCronService() *sessioncron.Service {
	if s.app != nil && s.app.SessionCron != nil {
		return s.app.SessionCron
	}
	return sessioncron.Default()
}

// handleListSessionCrons lists the scheduled jobs of a session.
// GET /api/v1/sessions/{id}/crons
func (s *Server) handleListSessionCrons(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("id")
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}
	jobs := []cronJobResponse{}
	if svc := s.sessionCronService(); svc != nil {
		for _, j := range svc.List(sessionID) {
			jobs = append(jobs, toCronJobResponse(j))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sessionID, "crons": jobs})
}

// handleDeleteSessionCron cancels one scheduled job of a session.
// DELETE /api/v1/sessions/{id}/crons/{cronId}
func (s *Server) handleDeleteSessionCron(w http.ResponseWriter, r *http.Request) {
	sessionID, cronID := r.PathValue("id"), r.PathValue("cronId")
	if sessionID == "" || cronID == "" {
		writeError(w, http.StatusBadRequest, "session id and cron id required")
		return
	}
	svc := s.sessionCronService()
	if svc == nil || !svc.Delete(sessionID, cronID) {
		writeError(w, http.StatusNotFound, "scheduled job not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session_id": sessionID, "id": cronID, "deleted": true})
}
