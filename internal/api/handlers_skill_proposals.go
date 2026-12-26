package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/skills"
)

// Skill proposal review (pending SKILL.md patches, new skills and learned-rule
// retirements). Applying is always an explicit human action through these
// endpoints, the CLI, the TUI or ACP; nothing applies a proposal by itself.

// proposalManager returns the proposal store of the server's project; tests
// may override proposalManagerFor.
var proposalManagerFor = func() *skills.ProposalManager {
	return skills.NewProposalManager(config.WorkingDirectory(), "")
}

func validProposalStatus(s string) bool {
	switch s {
	case "", skills.ProposalPending, skills.ProposalApplied, skills.ProposalRejected, skills.ProposalStale, skills.ProposalRolledBack:
		return true
	}
	return false
}

// handleListSkillProposals handles GET /api/v1/skills/proposals[?status=...].
func (s *Server) handleListSkillProposals(w http.ResponseWriter, r *http.Request) {
	status := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	if !validProposalStatus(status) {
		writeError(w, http.StatusBadRequest, "status must be pending, applied, rejected, stale or rolled_back")
		return
	}
	pm := proposalManagerFor()
	list, err := pm.List(status)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if list == nil {
		list = []skills.Proposal{}
	}
	pending, _ := pm.ProposalCounts()
	writeJSON(w, http.StatusOK, map[string]any{"proposals": list, "pending": pending})
}

// handleSkillProposalCount handles GET /api/v1/skills/proposals/count.
func (s *Server) handleSkillProposalCount(w http.ResponseWriter, r *http.Request) {
	pending, fresh := proposalManagerFor().ProposalCounts()
	writeJSON(w, http.StatusOK, map[string]int{"pending": pending, "new": fresh})
}

// handleSkillProposalsSeen handles POST /api/v1/skills/proposals/seen.
func (s *Server) handleSkillProposalsSeen(w http.ResponseWriter, r *http.Request) {
	if err := proposalManagerFor().MarkSeen(); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleGetSkillProposal handles GET /api/v1/skills/proposals/{id}.
func (s *Server) handleGetSkillProposal(w http.ResponseWriter, r *http.Request) {
	p, err := proposalManagerFor().Get(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// handleApplySkillProposal handles POST /api/v1/skills/proposals/{id}/apply.
func (s *Server) handleApplySkillProposal(w http.ResponseWriter, r *http.Request) {
	pm := proposalManagerFor()
	id := r.PathValue("id")
	entry, err := pm.Apply(id, "webui")
	if err != nil {
		switch {
		case errors.Is(err, skills.ErrNotFound):
			writeError(w, http.StatusNotFound, err.Error())
		default:
			writeError(w, http.StatusConflict, err.Error())
		}
		return
	}
	p, _ := pm.Get(id)
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p, "ledger_id": entry.ID})
}

// handleRejectSkillProposal handles POST /api/v1/skills/proposals/{id}/reject.
func (s *Server) handleRejectSkillProposal(w http.ResponseWriter, r *http.Request) {
	pm := proposalManagerFor()
	id := r.PathValue("id")
	if err := pm.Reject(id); err != nil {
		if errors.Is(err, skills.ErrNotFound) {
			writeError(w, http.StatusNotFound, err.Error())
		} else {
			writeError(w, http.StatusConflict, err.Error())
		}
		return
	}
	p, _ := pm.Get(id)
	writeJSON(w, http.StatusOK, map[string]any{"proposal": p})
}
