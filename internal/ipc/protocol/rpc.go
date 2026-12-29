// Copyright 2025 The Pando Authors. All rights reserved.
// Use of this source code is governed by a MIT-style license.

package protocol

// RPC method name constants used for JSON-RPC 2.0 calls over the ROUTER socket.
const (
	// MethodStateSync requests a full state snapshot from the primary instance.
	MethodStateSync = "state.sync"
	// MethodSessionList requests the full list of sessions.
	MethodSessionList = "session.list"
	// MethodSessionGet requests a single session by ID.
	MethodSessionGet = "session.get"
	// MethodSessionActivate requests changing the active session.
	MethodSessionActivate = "session.activate"
	// MethodMessageSend sends a user message to a session.
	MethodMessageSend = "message.send"
	// MethodSessionInterrupt cancels the running LLM call for a session.
	MethodSessionInterrupt = "session.interrupt"
	// MethodInstancePing checks that the instance is alive.
	MethodInstancePing = "instance.ping"
	// MethodInstanceInfo retrieves detailed instance information.
	MethodInstanceInfo = "instance.info"
	// MethodMessageList requests the message history for a session.
	MethodMessageList = "message.list"
	// MethodDelegationRun runs a delegated prompt in a fresh ephemeral session on
	// the target instance and returns the captured assistant output synchronously
	// (hot-peer delegation, B3). Only handled when the target opted in via
	// AcceptDelegations; otherwise the handler returns a typed refusal.
	MethodDelegationRun = "delegation.run"
	// MethodDelegationCancel best-effort cancels an in-flight delegated session on
	// the target by its session id (the caller uses this on ctx cancellation).
	MethodDelegationCancel = "delegation.cancel"
	// MethodDelegationStatus queries the state (and, if finished, the cached
	// result) of a past or in-flight delegation by its correlation id. It lets a
	// caller that restarted mid-delegation recover the outcome of a delegation it
	// can no longer hold a blocking call open for (external re-attach, A2). It is a
	// read-only query: it never re-runs the delegation. Requires DelegationProtocol
	// >= 2 on the target; older peers do not register it.
	MethodDelegationStatus = "delegation.status"
	// MethodFollowerSync is sent by a follower to the leader to report the
	// sessions and messages it wrote to the shared database and the sessions it
	// is running. The leader re-reads the rows and republishes them on its
	// in-process brokers so its UIs follow work done by other processes
	// (mesnada subagents), and marks those sessions busy elsewhere.
	MethodFollowerSync = "follower.sync"
)

// Change kinds reported in FollowerChange.Kind.
const (
	ChangeCreated = "created"
	ChangeUpdated = "updated"
	ChangeDeleted = "deleted"
)

// FollowerChange identifies one row a follower changed. The database stays the
// source of truth: only ids travel, the leader reads the row itself.
type FollowerChange struct {
	ID string `json:"id"`
	// SessionID is set for message changes.
	SessionID string `json:"session_id,omitempty"`
	// Kind is one of the Change* constants.
	Kind string `json:"kind"`
}

// FollowerSyncParams is the parameter struct for follower.sync. BusySessions is
// the complete set of sessions the follower is running right now (not a
// delta): the leader replaces what it knew about that instance and forgets it
// when no sync arrives within its TTL, so a crashed follower never leaves a
// session locked.
type FollowerSyncParams struct {
	InstanceID   string           `json:"instance_id"`
	BusySessions []string         `json:"busy_sessions"`
	Sessions     []FollowerChange `json:"sessions,omitempty"`
	Messages     []FollowerChange `json:"messages,omitempty"`
}

// DelegationProtocolVersion is the wire version of the delegation.run contract.
// A caller must observe a peer advertising DelegationProtocol >= this value (via
// PingResult) before routing a delegation to it; capability negotiation fails
// closed so a peer that is too old (advertising 0) is simply never used.
//
// Version history:
//   - 1: delegation.run + delegation.cancel.
//   - 2: adds delegation.status (correlation-id state/result query) used for
//     cross-restart re-attach. A caller needs >= 2 to attempt recovery.
const DelegationProtocolVersion = 2

// DelegationRunParams is the parameter struct for delegation.run. The software
// owns all launch metadata; the caller passes only the rendered prompt plus the
// optional persona/model overrides and the correlation id used for idempotency.
type DelegationRunParams struct {
	Prompt        string `json:"prompt"`
	Cwd           string `json:"cwd,omitempty"`
	Persona       string `json:"persona,omitempty"`
	Model         string `json:"model,omitempty"`
	CorrelationID string `json:"correlation_id,omitempty"`
	// Depth is the delegation nesting level the delegated session runs at, so
	// the target enforces mesnada.delegation.maxDepth for spawns made from it.
	// Nil (an older caller) leaves the target's own process level in effect.
	Depth *int `json:"depth,omitempty"`
}

// DelegationRunResult is the response for delegation.run. Output is the full
// assistant message text for the turn (the caller feeds it to conclusion.Enrich
// to extract the <pando:conclusion> block); SessionID is the ephemeral session
// created on the target for correlation/recovery.
type DelegationRunResult struct {
	SessionID  string `json:"session_id"`
	Output     string `json:"output"`
	StopReason string `json:"stop_reason,omitempty"`
	// Model and Persona report what the delegated session actually ran with
	// (additive, omitempty: older peers leave them empty). Display-only.
	Model   string `json:"model,omitempty"`
	Persona string `json:"persona,omitempty"`
}

// Delegation lifecycle states reported by delegation.status.
const (
	// DelegationStateRunning means the delegation is still executing on the target.
	DelegationStateRunning = "running"
	// DelegationStateCompleted means the delegation finished and its result is
	// available in the status response (from the target's bounded result cache).
	DelegationStateCompleted = "completed"
	// DelegationStateUnknown means the target has no record of this correlation id
	// (never seen, or evicted from the bounded cache). The caller treats it like an
	// unreachable peer: fall back to marking the task failed.
	DelegationStateUnknown = "unknown"
)

// DelegationStatusParams is the parameter struct for delegation.status. It keys on
// the caller-owned CorrelationID — the same key used for delegation.cancel — so a
// caller that restarted can look up a delegation it issued before the restart
// without knowing the target's ephemeral session id.
type DelegationStatusParams struct {
	CorrelationID string `json:"correlation_id"`
}

// DelegationStatusResult is the response for delegation.status. State is one of the
// DelegationState* constants. When State == completed the Output/SessionID/StopReason
// fields carry the same payload delegation.run would have returned, so the caller
// can feed Output through conclusion.Enrich exactly as for an in-process run.
type DelegationStatusResult struct {
	State      string `json:"state"`
	SessionID  string `json:"session_id,omitempty"`
	Output     string `json:"output,omitempty"`
	StopReason string `json:"stop_reason,omitempty"`
	// Model and Persona mirror DelegationRunResult (additive, omitempty).
	Model   string `json:"model,omitempty"`
	Persona string `json:"persona,omitempty"`
}

// DelegationCancelParams is the parameter struct for delegation.cancel. It keys
// on the caller-owned CorrelationID rather than the target's session id, because
// the synchronous delegation.run RPC only returns the session id AFTER the turn
// completes — so a caller cancelling an in-flight delegation has only the
// correlation id it supplied in DelegationRunParams. The target maps the
// correlation id to the live ephemeral session while the run is in flight.
type DelegationCancelParams struct {
	CorrelationID string `json:"correlation_id"`
}

// StateSyncParams is the parameter struct for the state.sync RPC method.
type StateSyncParams struct {
	ProjectID string `json:"project_id,omitempty"`
}

// StateSyncResult is the response for state.sync.
type StateSyncResult struct {
	Sessions        []SessionPayload `json:"sessions"`
	ActiveSessionID string           `json:"active_session_id,omitempty"`
	InstanceID      string           `json:"instance_id"`
}

// SessionGetParams is the parameter struct for session.get.
type SessionGetParams struct {
	SessionID string `json:"session_id"`
}

// SessionActivateParams is the parameter struct for session.activate.
type SessionActivateParams struct {
	SessionID string `json:"session_id"`
}

// MessageSendParams is the parameter struct for message.send.
type MessageSendParams struct {
	SessionID string `json:"session_id"`
	Content   string `json:"content"`
}

// SessionInterruptParams is the parameter struct for session.interrupt.
type SessionInterruptParams struct {
	SessionID string `json:"session_id"`
}

// MessageListParams is the parameter struct for message.list.
type MessageListParams struct {
	SessionID string `json:"session_id"`
}

// OKResult is a generic success response.
type OKResult struct {
	OK bool `json:"ok"`
}

// DBCompactResult reports a database compaction (`pando db compact`, /db-compact). Sizes are in bytes; Mode is
// "full" or "incremental"; Freed is SizeBefore-SizeAfter (may be negative if the
// database grew between measurements).
type DBCompactResult struct {
	Mode       string `json:"mode"`
	SizeBefore int64  `json:"size_before"`
	SizeAfter  int64  `json:"size_after"`
	Freed      int64  `json:"freed"`
}

// PingResult is the response for instance.ping. It doubles as the delegation
// capability advertisement: AcceptsDelegations + DelegationProtocol let a caller
// learn, in the same round-trip that confirms liveness, whether this peer will
// accept a delegation.run and at which wire version. Older peers omit these
// fields (false/0), so capability negotiation fails closed.
type PingResult struct {
	Status     string `json:"status"`
	InstanceID string `json:"instance_id"`
	Uptime     string `json:"uptime"`
	// AcceptsDelegations is true when this instance opted in (AcceptDelegations)
	// and therefore handles delegation.run.
	AcceptsDelegations bool `json:"accepts_delegations,omitempty"`
	// DelegationProtocol is the wire version of the delegation.run contract this
	// instance speaks; 0/absent means "does not accept delegations".
	DelegationProtocol int `json:"delegation_protocol,omitempty"`
}
