package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/hostgate"
	"github.com/digiogithub/pando/internal/mesnada/depth"
	"github.com/digiogithub/pando/pkg/mesnada/models"
)

// ErrNoWarmTarget signals that a delegated task cannot (or must not) be served by
// a warm per-project instance — e.g. the project is unregistered, has no config,
// is served by an external editor instance, auto-start is disabled with nothing
// running, or the per-instance concurrency cap is reached. The orchestrator falls
// back to the cold subprocess path when a resolver returns this. Any other error
// from RunWarm is treated as a genuine warm-run failure (terminal-failed task).
var ErrNoWarmTarget = errors.New("no warm target available; use cold path")

// ErrWarmCapReached is a more specific flavour of ErrNoWarmTarget: the project
// HAS a warm instance but it is at its concurrency cap (and the warm queue, if
// any, is full), so this delegation falls back to the cold path. It wraps
// ErrNoWarmTarget so existing `errors.Is(err, ErrNoWarmTarget)` cold-path checks
// keep working; the warm resolver adapter returns it (instead of plain
// ErrNoWarmTarget) only for cap-driven fallbacks so the orchestrator can count
// them separately for telemetry (item E1).
var ErrWarmCapReached = fmt.Errorf("warm instance concurrency cap reached: %w", ErrNoWarmTarget)

// WarmRunResult is the captured outcome of running a delegated prompt inside a
// warm per-project ACP instance. It mirrors internal/project.DelegateResult but
// lives here so the orchestrator stays free of an internal/project import cycle
// (the adapter that bridges the two lives in internal/app).
type WarmRunResult struct {
	// ChildSessionID is the ACP session id created in the warm child for this run.
	ChildSessionID string
	// Output is the agent's full streamed message text for the turn.
	Output string
	// StopReason is the ACP stop reason reported by the child (e.g. end_turn).
	StopReason string
	// External is true when the run was served by an external (editor-launched)
	// peer over the IPC bus (hot-peer delegation, B3) rather than a manager-spawned
	// warm child. Used only for metrics attribution (externalHits).
	External bool
	// Web is true when the run was served by a manager-owned project web child
	// over IPC rather than an ACP warm child or external peer. Used only for
	// metrics attribution (webHits).
	Web bool
	// Model and Persona are the model and persona the warm session actually ran
	// with, as reported by the child (ACP session state or IPC result). Empty
	// when the child did not report them (item E2).
	Model   string
	Persona string
}

// WarmTargetResolver routes a delegated task to a warm per-project ACP instance,
// capturing its conclusion over the wire instead of cold-spawning a CLI. It is
// implemented by an adapter over internal/project.Manager and injected into the
// orchestrator to avoid an import cycle (same pattern as ProjectResolver /
// ModelResolver).
type WarmTargetResolver interface {
	// RunWarm runs promptText inside a warm instance for the given project,
	// applying the reuse-then-autostart policy and the per-instance concurrency
	// cap. projectID may be empty, in which case projectPath is resolved to a
	// registered project. correlationID is the task's idempotency key, threaded
	// through for external (IPC) delegation so a cancel targets the right run; it
	// may be empty. It returns ErrNoWarmTarget when the project cannot be served by
	// a warm instance so the caller takes the cold path.
	RunWarm(ctx context.Context, projectID, projectPath, promptText, correlationID string) (*WarmRunResult, error)
}

// ExternalRecoveryState is the outcome of querying an external peer for a past
// delegation's status during cross-restart recovery (A2). It is an orchestrator-
// local enum so the orchestrator stays free of an internal/ipc/protocol import; the
// app adapter maps the protocol's "completed"/"running"/"unknown" strings onto it.
type ExternalRecoveryState int

const (
	// RecoveryUnknown: the peer has no record of the delegation, or it could not be
	// contacted — treat like today's behaviour and mark the task failed.
	RecoveryUnknown ExternalRecoveryState = iota
	// RecoveryCompleted: the peer returned the finished delegation's result.
	RecoveryCompleted
	// RecoveryRunning: the delegation is still executing on the peer.
	RecoveryRunning
)

// ExternalDelegationRecoverer recovers the result of an external (editor-launched)
// peer delegation that was interrupted by a parent restart (A2). It is injected
// from internal/app over the project registry to avoid an import cycle (same
// pattern as WarmTargetResolver). It is read-only — it never re-runs a delegation.
type ExternalDelegationRecoverer interface {
	// RecoverExternalDelegation queries the peer serving the given project for the
	// state — and, when finished, the result — of the delegation identified by
	// correlationID. On RecoveryCompleted the returned *WarmRunResult carries the
	// recovered output; for RecoveryRunning/RecoveryUnknown it is nil. A non-nil
	// error means the peer was unreachable or declined (also handled as "cannot
	// recover" → mark failed).
	RecoverExternalDelegation(ctx context.Context, projectID, projectPath, correlationID string) (*WarmRunResult, ExternalRecoveryState, error)
}

// ProjectRef identifies a registered project, used by the spawn tool to target a
// specific project by id/name/path (item B1). Path is the project's working
// directory; Name its display name.
type ProjectRef struct {
	ID   string
	Name string
	Path string
}

// ProjectRefResolver resolves a free-form project reference (registry id, display
// name, or directory path) to a registered project, and lists registered projects
// for building helpful error messages. It is injected from internal/app over the
// project registry to avoid an import cycle (same pattern as WarmTargetResolver).
type ProjectRefResolver interface {
	// ResolveProjectRef returns the registered project matching ref, or ok=false
	// when none matches.
	ResolveProjectRef(ctx context.Context, ref string) (ProjectRef, bool)
	// ListProjectRefs returns all registered projects (for error messages).
	ListProjectRefs(ctx context.Context) []ProjectRef
}

// ResolveProjectRef resolves a free-form project reference (id/name/path) to a
// registered project via the injected resolver. ok is false when no resolver is
// wired or no project matches.
func (o *Orchestrator) ResolveProjectRef(ctx context.Context, ref string) (ProjectRef, bool) {
	if o.projectRefResolver == nil {
		return ProjectRef{}, false
	}
	return o.projectRefResolver.ResolveProjectRef(ctx, ref)
}

// ProjectRefsSupported reports whether project-targeting is available (a resolver
// is wired). When false the spawn tool rejects the "project" argument instead of
// silently ignoring it.
func (o *Orchestrator) ProjectRefsSupported() bool {
	return o.projectRefResolver != nil
}

// ListProjectRefs returns all registered projects (used to build a helpful error
// when a project reference does not resolve). Returns nil when no resolver wired.
func (o *Orchestrator) ListProjectRefs(ctx context.Context) []ProjectRef {
	if o.projectRefResolver == nil {
		return nil
	}
	return o.projectRefResolver.ListProjectRefs(ctx)
}

// tryStartWarm attempts to run a delegated task inside a warm per-project
// instance instead of cold-spawning. It returns true when the task was handled
// by the warm path (success or warm-run failure — completion is driven here via
// onTaskComplete); false means the caller must take the cold path, with the task
// left untouched.
//
// Gating: warm routing is only attempted when delegation is enabled, the master
// ReuseWarmInstances flag is on, a resolver is wired, the task carries a
// project id or path, and the effective engine is Pando itself (or a previous
// warm-acp breadcrumb). Explicit CLI / third-party ACP engines must not be
// hijacked onto the warm path — they spawn their own subprocess. Otherwise
// this is a no-op returning false.
func (o *Orchestrator) tryStartWarm(task *models.Task) bool {
	if o.warmResolver == nil || !o.delegation.Enabled || !o.delegation.ReuseWarmInstances {
		return false
	}
	if task == nil || (task.ProjectID == "" && task.ProjectPath == "") {
		return false
	}
	if !models.IsWarmEligibleEngine(o.effectiveEngine(task)) {
		return false
	}

	o.metrics.recordWarmAttempt()
	start := time.Now()

	// In-flight breadcrumb: persist the task as a RUNNING warm-acp delegation
	// BEFORE the blocking warm run. This is not optional bookkeeping — RunWarm can
	// block for minutes, and a task left "pending" for that whole window is both
	// invisible in the orchestrator panel and, worse, still dispatchable: its claim
	// lease expires (DefaultClaimTTL), reclaimExpiredClaims returns it to the pool
	// and the next drain starts a SECOND run of the same prompt. Marking it running
	// closes that window (reclaim/drain only consider pending tasks) and keeps the
	// concurrency caps counting it.
	//
	// It doubles as the A2 recovery breadcrumb: if this process restarts mid-run,
	// recoverStaleTasks can try to recover the result from a surviving external peer
	// instead of failing the task. Reverted on a cold fallback so the cold path is
	// unchanged.
	origEngine, origStatus, origStartedAt := task.Engine, task.Status, task.StartedAt
	task.Engine = models.EngineWarmACP
	task.Status = models.TaskStatusRunning
	task.StartedAt = &start
	o.store.Save(task)

	// The warm instance runs many sessions in one process, so the task's nesting
	// level cannot ride on an env var: it travels in the context and the resolver
	// forwards it over the wire (ACP _meta / IPC params) to that session.
	// The run ends with the start-up gate: no process of this orchestrator exists
	// for it, so cancelling the task would not reach it.
	gateCtx, releaseGate := hostgate.Context(o.ctx)
	defer releaseGate()
	runCtx := depth.WithContext(gateCtx, task.Depth)
	res, err := o.warmResolver.RunWarm(runCtx, task.ProjectID, task.ProjectPath, task.Prompt, task.CorrelationID)
	if errors.Is(err, ErrNoWarmTarget) {
		// No warm target — leave the task untouched for the cold path. Revert the
		// breadcrumb first so the cold path sees the original task state. Count the
		// fallback, attributing the cap-driven subset separately for telemetry.
		task.Engine, task.Status, task.StartedAt = origEngine, origStatus, origStartedAt
		o.store.Save(task)
		o.metrics.recordColdFallback()
		if errors.Is(err, ErrWarmCapReached) {
			o.metrics.recordCapRejection()
		}
		return false
	}

	// A warm instance WAS used (success or run failure): drive completion here so
	// the conclusion pipeline (captureConclusion → supervisor) runs exactly once.
	// Per the bookkeeping decision, a delegated run always reaches a terminal
	// state so the parent loop can never hang.
	task.Engine = models.EngineWarmACP
	task.StartedAt = &start
	now := time.Now()
	task.CompletedAt = &now

	if err != nil {
		o.metrics.recordWarmFailure()
		task.Status = models.TaskStatusFailed
		task.Error = err.Error()
		log.Printf("task_event=warm_failed task_id=%s project_id=%q project_path=%q error=%q",
			task.ID, task.ProjectID, task.ProjectPath, err.Error())
	} else {
		o.metrics.recordWarmHit()
		if res.External {
			o.metrics.recordExternalHit()
		}
		if res.Web {
			o.metrics.recordWebHit()
		}
		task.Status = models.TaskStatusCompleted
		task.Output = res.Output
		task.ACPSessionID = res.ChildSessionID
		task.EffectiveModel = strings.TrimSpace(res.Model)
		task.EffectivePersona = strings.TrimSpace(res.Persona)
		if task.EffectivePersona == "" {
			// The orchestrator persona was applied to the prompt itself.
			task.EffectivePersona = strings.TrimSpace(task.Persona)
		}
		exit := 0
		task.ExitCode = &exit
		log.Printf("task_event=warm_completed task_id=%s project_id=%q child_session=%q stop_reason=%q output_len=%d",
			task.ID, task.ProjectID, res.ChildSessionID, res.StopReason, len(res.Output))
	}

	o.onTaskComplete(task)
	return true
}
