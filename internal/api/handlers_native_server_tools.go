package api

import (
	"encoding/json"
	"net/http"
	"sort"

	"github.com/digiogithub/pando/internal/config"
)

// NativeServerToolsResponse is the body of GET/PUT
// /api/v1/config/native-server-tools: the global provider-native web tool
// settings (config.NativeServerTools). Everything is off by default. The
// lists are never null.
type NativeServerToolsResponse struct {
	WebSearch      bool     `json:"webSearch"`
	WebFetch       bool     `json:"webFetch"`
	MaxUses        int      `json:"maxUses"`
	AllowedDomains []string `json:"allowedDomains"`
	BlockedDomains []string `json:"blockedDomains"`
	// AgentOverrides names the agents with their own nativeServerTools block
	// (it replaces the global one as a whole for that agent).
	AgentOverrides []string `json:"agentOverrides"`
}

// NativeServerToolsRequest is the PUT body.
type NativeServerToolsRequest struct {
	WebSearch      bool     `json:"webSearch"`
	WebFetch       bool     `json:"webFetch"`
	MaxUses        int      `json:"maxUses"`
	AllowedDomains []string `json:"allowedDomains"`
	BlockedDomains []string `json:"blockedDomains"`
}

func nativeServerToolsResponse() NativeServerToolsResponse {
	n := config.GlobalNativeServerTools()
	out := NativeServerToolsResponse{
		WebSearch:      n.WebSearch,
		WebFetch:       n.WebFetch,
		MaxUses:        n.MaxUses,
		AllowedDomains: append([]string{}, n.AllowedDomains...),
		BlockedDomains: append([]string{}, n.BlockedDomains...),
		AgentOverrides: []string{},
	}
	if c := config.Get(); c != nil {
		for name, a := range c.Agents {
			if a.NativeServerTools != nil {
				out.AgentOverrides = append(out.AgentOverrides, string(name))
			}
		}
		sort.Strings(out.AgentOverrides)
	}
	return out
}

// handleConfigNativeServerTools serves GET/PUT /api/v1/config/native-server-tools.
func (s *Server) handleConfigNativeServerTools(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		if config.Get() == nil {
			writeError(w, http.StatusInternalServerError, "configuration not loaded")
			return
		}
		writeJSON(w, http.StatusOK, nativeServerToolsResponse())
	case http.MethodPut:
		var req NativeServerToolsRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
		n := config.NativeServerTools{
			WebSearch:      req.WebSearch,
			WebFetch:       req.WebFetch,
			MaxUses:        req.MaxUses,
			AllowedDomains: req.AllowedDomains,
			BlockedDomains: req.BlockedDomains,
		}
		if _, err := config.NormalizeNativeServerTools(n); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := config.UpdateNativeServerTools(n); err != nil {
			writeConfigError(w, http.StatusInternalServerError, "failed to update native server tools: "+err.Error(), err)
			return
		}
		writeJSON(w, http.StatusOK, nativeServerToolsResponse())
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
