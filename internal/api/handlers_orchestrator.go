package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	mesnadaOrch "github.com/digiogithub/pando/internal/mesnada/orchestrator"
	mesnadaModels "github.com/digiogithub/pando/pkg/mesnada/models"
)

// TaskResponse is the JSON representation of an orchestrator task returned by the API.
type TaskResponse struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Prompt  string `json:"prompt"`
	Agent   string `json:"agent"`
	Model   string `json:"model"`
	Persona string `json:"persona,omitempty"`
	// EffectiveModel / EffectivePersona are what the delegated session actually
	// ran with when known (item E2); Model / Persona stay the requested values.
	EffectiveModel   string                    `json:"effective_model,omitempty"`
	EffectivePersona string                    `json:"effective_persona,omitempty"`
	Status           string                    `json:"status"`
	Progress         int                       `json:"progress"`
	Tokens           int                       `json:"tokens"`
	Output           string                    `json:"output,omitempty"`
	CurrentTool      string                    `json:"current_tool,omitempty"`
	ToolCalls        []*mesnadaModels.ToolCall `json:"tool_calls,omitempty"`
	CreatedAt        time.Time                 `json:"created_at"`
	UpdatedAt        time.Time                 `json:"updated_at"`

	// Additive, optional fields mirroring models.Task (all omitempty, so
	// existing clients are unaffected).
	WorkDir         string                    `json:"work_dir,omitempty"`
	Tags            []string                  `json:"tags,omitempty"`
	Dependencies    []string                  `json:"dependencies,omitempty"`
	Error           string                    `json:"error,omitempty"`
	ExitCode        *int                      `json:"exit_code,omitempty"`
	OutputTail      string                    `json:"output_tail,omitempty"`
	StartedAt       *time.Time                `json:"started_at,omitempty"`
	CompletedAt     *time.Time                `json:"completed_at,omitempty"`
	ACPSessionID    string                    `json:"acp_session_id,omitempty"`
	ACPMode         string                    `json:"acp_mode,omitempty"`
	ACPStatus       *mesnadaModels.ACPStatus  `json:"acp_status,omitempty"`
	ParentSessionID string                    `json:"parent_session_id,omitempty"`
	ParentTaskID    string                    `json:"parent_task_id,omitempty"`
	ProjectID       string                    `json:"project_id,omitempty"`
	ProjectPath     string                    `json:"project_path,omitempty"`
	ProjectName     string                    `json:"project_name,omitempty"`
	Conclusion      *mesnadaModels.Conclusion `json:"conclusion,omitempty"`
}

// taskToResponse converts a models.Task into a TaskResponse.
func taskToResponse(t *mesnadaModels.Task) TaskResponse {
	progress := 0
	if t.Progress != nil {
		progress = t.Progress.Percentage
	}

	updatedAt := t.CreatedAt
	if t.CompletedAt != nil {
		updatedAt = *t.CompletedAt
	} else if t.StartedAt != nil {
		updatedAt = *t.StartedAt
	}

	return TaskResponse{
		ID:               t.ID,
		Name:             truncateTaskPrompt(t.Prompt, 80),
		Prompt:           t.Prompt,
		Agent:            string(t.Engine),
		Model:            t.Model,
		Persona:          t.Persona,
		EffectiveModel:   t.EffectiveModel,
		EffectivePersona: t.EffectivePersona,
		Status:           string(t.Status),
		Progress:         progress,
		Output:           t.Output,
		CurrentTool:      t.CurrentTool,
		ToolCalls:        t.ToolCalls,
		CreatedAt:        t.CreatedAt,
		UpdatedAt:        updatedAt,

		WorkDir:         t.WorkDir,
		Tags:            t.Tags,
		Dependencies:    t.Dependencies,
		Error:           t.Error,
		ExitCode:        t.ExitCode,
		OutputTail:      t.OutputTail,
		StartedAt:       t.StartedAt,
		CompletedAt:     t.CompletedAt,
		ACPSessionID:    t.ACPSessionID,
		ACPMode:         t.ACPMode,
		ACPStatus:       t.ACPStatus,
		ParentSessionID: t.ParentSessionID,
		ParentTaskID:    t.ParentTaskID,
		ProjectID:       t.ProjectID,
		ProjectPath:     t.ProjectPath,
		ProjectName:     t.ProjectName,
		Conclusion:      t.Conclusion,
	}
}

func truncateTaskPrompt(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max-3] + "..."
}

// handleGetTasks returns the list of orchestrator tasks.
// GET /api/v1/orchestrator/tasks
func (s *Server) handleGetTasks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.app.MesnadaOrchestrator == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"tasks": []TaskResponse{},
			"total": 0,
		})
		return
	}

	tasks, err := s.app.MesnadaOrchestrator.ListTasks(mesnadaModels.ListRequest{})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list tasks: "+err.Error())
		return
	}

	responses := make([]TaskResponse, 0, len(tasks))
	for _, t := range tasks {
		responses = append(responses, taskToResponse(t))
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"tasks": responses,
		"total": len(responses),
	})
}

// handleGetDelegationMetrics returns the orchestrator's delegation routing /
// re-entry counters (item E1): warm-vs-cold hit rate, cap rejections, and
// resurrection / live-injection counts.
// GET /api/v1/orchestrator/delegation/metrics
func (s *Server) handleGetDelegationMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.app.MesnadaOrchestrator == nil {
		writeJSON(w, http.StatusOK, mesnadaOrch.DelegationMetricsSnapshot{})
		return
	}

	writeJSON(w, http.StatusOK, s.app.MesnadaOrchestrator.DelegationMetrics())
}

// CreateTaskRequest is the body for POST /api/v1/orchestrator/tasks.
type CreateTaskRequest struct {
	Prompt       string   `json:"prompt"`
	WorkDir      string   `json:"work_dir,omitempty"`
	Model        string   `json:"model,omitempty"`
	Engine       string   `json:"engine,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	Dependencies []string `json:"dependencies,omitempty"`
	Background   bool     `json:"background"`
}

// handleCreateTask creates a new orchestrator task.
// POST /api/v1/orchestrator/tasks
func (s *Server) handleCreateTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.app.MesnadaOrchestrator == nil {
		writeError(w, http.StatusServiceUnavailable, "orchestrator is not enabled")
		return
	}

	var req CreateTaskRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	if strings.TrimSpace(req.Prompt) == "" {
		writeError(w, http.StatusBadRequest, "prompt is required")
		return
	}

	spawnReq := mesnadaModels.SpawnRequest{
		Prompt:       req.Prompt,
		WorkDir:      req.WorkDir,
		Model:        req.Model,
		Engine:       mesnadaModels.Engine(req.Engine),
		Tags:         req.Tags,
		Dependencies: req.Dependencies,
		Background:   true, // always run in background from the API
	}

	task, err := s.app.MesnadaOrchestrator.Spawn(r.Context(), spawnReq)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create task: "+err.Error())
		return
	}

	writeJSON(w, http.StatusCreated, taskToResponse(task))
}

// handleGetTaskByID returns the detail of a single orchestrator task.
// GET /api/v1/orchestrator/tasks/{id}
func (s *Server) handleGetTaskByID(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.app.MesnadaOrchestrator == nil {
		writeError(w, http.StatusServiceUnavailable, "orchestrator is not enabled")
		return
	}

	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "task id is required")
		return
	}

	task, err := s.app.MesnadaOrchestrator.GetTask(id)
	if err != nil {
		writeError(w, http.StatusNotFound, "task not found")
		return
	}

	writeJSON(w, http.StatusOK, taskToResponse(task))
}

// handleDeleteTask cancels (if running) and removes a task from the store.
// DELETE /api/v1/orchestrator/tasks/{id}
func (s *Server) handleDeleteTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.app.MesnadaOrchestrator == nil {
		writeError(w, http.StatusServiceUnavailable, "orchestrator is not enabled")
		return
	}

	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "task id is required")
		return
	}

	if err := s.app.MesnadaOrchestrator.Delete(id); err != nil {
		if strings.Contains(err.Error(), "task not found") {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to delete task: "+err.Error())
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// handleCancelTask cancels an in-progress task without removing it.
// POST /api/v1/orchestrator/tasks/{id}/cancel
func (s *Server) handleCancelTask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	if s.app.MesnadaOrchestrator == nil {
		writeError(w, http.StatusServiceUnavailable, "orchestrator is not enabled")
		return
	}

	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "task id is required")
		return
	}

	if err := s.app.MesnadaOrchestrator.Cancel(id); err != nil {
		if strings.Contains(err.Error(), "task not found") {
			writeError(w, http.StatusNotFound, "task not found")
			return
		}
		if strings.Contains(err.Error(), "already in terminal state") {
			writeError(w, http.StatusConflict, err.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "failed to cancel task: "+err.Error())
		return
	}

	task, err := s.app.MesnadaOrchestrator.GetTask(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to retrieve updated task")
		return
	}

	writeJSON(w, http.StatusOK, taskToResponse(task))
}
