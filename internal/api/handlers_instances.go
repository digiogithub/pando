// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/digiogithub/pando/internal/instanceregistry"
	ipc "github.com/digiogithub/pando/internal/ipc"
	"github.com/digiogithub/pando/internal/ipc/protocol"
)

// instanceResponse is the JSON wire representation of a running Pando instance.
type instanceResponse struct {
	InstanceID       string    `json:"instance_id"`
	Path             string    `json:"path"`
	PID              int       `json:"pid"`
	PubPort          int       `json:"pub_port"`
	RPCPort          int       `json:"rpc_port"`
	WebPort          int       `json:"web_port,omitempty"`
	StartedAt        time.Time `json:"started_at"`
	Mode             string    `json:"mode"`
	ParentInstanceID string    `json:"parent_instance_id,omitempty"`
	IsPrimary        bool      `json:"is_primary"`
}

func entryToResponse(e *instanceregistry.Entry) instanceResponse {
	return instanceResponse{
		InstanceID:       e.InstanceID,
		Path:             e.Path,
		PID:              e.PID,
		PubPort:          e.PubPort,
		RPCPort:          e.RPCPort,
		WebPort:          e.WebPort,
		StartedAt:        e.StartedAt,
		Mode:             string(e.Mode),
		ParentInstanceID: e.ParentInstanceID,
		IsPrimary:        e.IsPrimary,
	}
}

// handleListInstances handles GET /api/v1/instances.
// Returns all live Pando instances registered in instanceregistry.
func (s *Server) handleListInstances(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}

	reg := instanceregistry.New()
	entries, err := reg.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to list instances: "+err.Error())
		return
	}

	responses := make([]instanceResponse, len(entries))
	for i, e := range entries {
		responses[i] = entryToResponse(e)
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"instances": responses})
}

// handleGetInstance handles GET /api/v1/instances/{id}.
// Returns a single instance by its InstanceID.
func (s *Server) handleGetInstance(w http.ResponseWriter, r *http.Request) {
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}

	writeJSON(w, http.StatusOK, entryToResponse(entry))
}

// handleInstanceStream handles GET /api/v1/instances/{id}/stream.
// Proxies the remote instance's ZMQ PUB stream as Server-Sent Events.
func (s *Server) handleInstanceStream(w http.ResponseWriter, r *http.Request) {
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}
	id := r.PathValue("id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}

	if entry.PubPort == 0 {
		writeError(w, http.StatusServiceUnavailable, "instance has no PUB port registered")
		return
	}

	pubEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", entry.PubPort)

	client, err := ipc.NewClientForWorkdir(r.Context(), entry.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create IPC client: "+err.Error())
		return
	}
	defer client.Close()

	// Subscribe to all topics from the remote instance.
	envCh, err := client.SubscribeTo(pubEndpoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to subscribe to instance stream: "+err.Error())
		return
	}

	// Set SSE headers.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}

	// Stream events until the client disconnects or the context is cancelled.
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case env, open := <-envCh:
			if !open {
				return
			}
			// Encode the full envelope as JSON and send as an SSE data line.
			data, err := json.Marshal(env)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

// handleInstanceListSessions handles GET /api/v1/instances/{id}/sessions.
// Returns the list of sessions of a remote instance via RPC session.list.
func (s *Server) handleInstanceListSessions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}

	instanceID := r.PathValue("id")
	if instanceID == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(instanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}
	if entry.RPCPort == 0 {
		writeError(w, http.StatusServiceUnavailable, "instance has no RPC port registered")
		return
	}

	rpcEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", entry.RPCPort)
	client, err := ipc.NewClientForWorkdir(r.Context(), entry.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create IPC client: "+err.Error())
		return
	}
	defer client.Close()

	callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	result, err := client.Call(callCtx, rpcEndpoint, protocol.MethodSessionList, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to list sessions: "+err.Error())
		return
	}

	// session.list returns a bare JSON array of SessionPayload. The web UI expects
	// an envelope object, so normalise it here instead of changing the RPC contract
	// (remoteview and the IPC tests rely on the array form).
	var sessions []protocol.SessionPayload
	if err := json.Unmarshal(result, &sessions); err != nil {
		writeError(w, http.StatusBadGateway, "invalid session list payload: "+err.Error())
		return
	}
	if sessions == nil {
		sessions = []protocol.SessionPayload{}
	}

	// Same windowing as the local /api/v1/sessions endpoint: the remote list is
	// already ordered newest-first, so the UI can page through it.
	limit, offset := paginationParams(r, defaultSessionPageSize)
	total := len(sessions)
	page := paginate(sessions, limit, offset)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"sessions": page,
		"total":    total,
		"limit":    limit,
		"offset":   offset,
		"has_more": offset+len(page) < total,
	})
}

// handleInstanceListMessages handles GET /api/v1/instances/{id}/sessions/{sid}/messages.
// Returns the message history of a remote session via RPC message.list.
func (s *Server) handleInstanceListMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}

	instanceID := r.PathValue("id")
	sessionID := r.PathValue("sid")
	if instanceID == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(instanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}
	if entry.RPCPort == 0 {
		writeError(w, http.StatusServiceUnavailable, "instance has no RPC port registered")
		return
	}

	rpcEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", entry.RPCPort)
	client, err := ipc.NewClientForWorkdir(r.Context(), entry.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create IPC client: "+err.Error())
		return
	}
	defer client.Close()

	callCtx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	result, err := client.Call(callCtx, rpcEndpoint, protocol.MethodMessageList, protocol.MessageListParams{SessionID: sessionID})
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to list messages: "+err.Error())
		return
	}

	var messages []protocol.MessagePayload
	if err := json.Unmarshal(result, &messages); err != nil {
		writeError(w, http.StatusBadGateway, "invalid message list payload: "+err.Error())
		return
	}
	if messages == nil {
		messages = []protocol.MessagePayload{}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{"messages": messages})
}

// handleInstanceGetSession handles GET /api/v1/instances/{id}/sessions/{sid}.
// Returns the state of a specific session on a remote instance via RPC session.get.
func (s *Server) handleInstanceGetSession(w http.ResponseWriter, r *http.Request) {
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	instanceID := r.PathValue("id")
	sessionID := r.PathValue("sid")

	if instanceID == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(instanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}
	if entry.RPCPort == 0 {
		writeError(w, http.StatusServiceUnavailable, "instance has no RPC port registered")
		return
	}

	rpcEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", entry.RPCPort)
	client, err := ipc.NewClientForWorkdir(r.Context(), entry.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create IPC client: "+err.Error())
		return
	}
	defer client.Close()

	params := protocol.SessionGetParams{SessionID: sessionID}

	callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	result, err := client.Call(callCtx, rpcEndpoint, protocol.MethodSessionGet, params)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to get session: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, result)
}

// handleInstanceSessionStream handles GET /api/v1/instances/{id}/sessions/{sid}/stream.
// Proxies the remote instance's ZMQ PUB stream as SSE, filtering events by session_id.
func (s *Server) handleInstanceSessionStream(w http.ResponseWriter, r *http.Request) {
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}
	instanceID := r.PathValue("id")
	sessionID := r.PathValue("sid")

	if instanceID == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(instanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}
	if entry.PubPort == 0 {
		writeError(w, http.StatusServiceUnavailable, "instance has no PUB port registered")
		return
	}

	pubEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", entry.PubPort)
	client, err := ipc.NewClientForWorkdir(r.Context(), entry.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create IPC client: "+err.Error())
		return
	}
	defer client.Close()

	envCh, err := client.SubscribeTo(pubEndpoint)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to subscribe to instance stream: "+err.Error())
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case env, open := <-envCh:
			if !open {
				return
			}
			// Filter by session_id: only forward envelopes that contain the target session.
			// We do a simple JSON marshal and check; non-session events (heartbeat, etc.)
			// are forwarded as-is so the client can handle them.
			data, err := json.Marshal(env)
			if err != nil {
				continue
			}
			// Only forward events related to the requested session_id. The session
			// can be carried either on the envelope (sessionId) or inside the
			// payload (session_id); events with neither are forwarded as-is.
			var raw map[string]interface{}
			if jsonErr := json.Unmarshal(data, &raw); jsonErr == nil {
				if sid, ok := raw["sessionId"].(string); ok && sid != "" && sid != sessionID {
					continue
				}
				if payload, ok := raw["payload"].(map[string]interface{}); ok {
					if sid, ok := payload["session_id"].(string); ok && sid != "" && sid != sessionID {
						continue
					}
				}
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

// handleInstanceCancelSession handles DELETE /api/v1/instances/{id}/sessions/{sid}/cancel.
// Interrupts an ongoing LLM generation on a remote session via RPC session.interrupt.
func (s *Server) handleInstanceCancelSession(w http.ResponseWriter, r *http.Request) {
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}
	if r.Method != http.MethodDelete {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	instanceID := r.PathValue("id")
	sessionID := r.PathValue("sid")

	if instanceID == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(instanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}
	if entry.RPCPort == 0 {
		writeError(w, http.StatusServiceUnavailable, "instance has no RPC port registered")
		return
	}

	rpcEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", entry.RPCPort)
	client, err := ipc.NewClientForWorkdir(r.Context(), entry.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create IPC client: "+err.Error())
		return
	}
	defer client.Close()

	params := protocol.SessionInterruptParams{SessionID: sessionID}

	callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	_, err = client.Call(callCtx, rpcEndpoint, protocol.MethodSessionInterrupt, params)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to interrupt session: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// instanceSendMessageRequest is the body accepted by POST /api/v1/instances/{id}/sessions/{sid}/message.
type instanceSendMessageRequest struct {
	Content string `json:"content"`
}

// handleInstanceSendMessage handles POST /api/v1/instances/{id}/sessions/{sid}/message.
// Sends a user message to a session on a remote instance via RemoteControl.
func (s *Server) handleInstanceSendMessage(w http.ResponseWriter, r *http.Request) {
	if s.isProjectChildMode() {
		s.writeChildModeUnavailable(w)
		return
	}
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	instanceID := r.PathValue("id")
	sessionID := r.PathValue("sid")

	if instanceID == "" {
		writeError(w, http.StatusBadRequest, "instance id required")
		return
	}
	if sessionID == "" {
		writeError(w, http.StatusBadRequest, "session id required")
		return
	}

	var req instanceSendMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.Content == "" {
		writeError(w, http.StatusBadRequest, "content is required")
		return
	}

	reg := instanceregistry.New()
	entry, err := reg.Get(instanceID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to get instance: "+err.Error())
		return
	}
	if entry == nil {
		writeError(w, http.StatusNotFound, "instance not found")
		return
	}

	if entry.RPCPort == 0 {
		writeError(w, http.StatusServiceUnavailable, "instance has no RPC port registered")
		return
	}

	rpcEndpoint := fmt.Sprintf("tcp://127.0.0.1:%d", entry.RPCPort)

	client, err := ipc.NewClientForWorkdir(r.Context(), entry.Path)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to create IPC client: "+err.Error())
		return
	}
	defer client.Close()

	params := protocol.MessageSendParams{
		SessionID: sessionID,
		Content:   req.Content,
	}

	callCtx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	_, err = client.Call(callCtx, rpcEndpoint, protocol.MethodMessageSend, params)
	if err != nil {
		writeError(w, http.StatusBadGateway, "failed to send message: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
