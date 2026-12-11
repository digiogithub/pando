package tools

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/permission"
	"github.com/digiogithub/pando/internal/sessioncron"
)

// Names of the session cron tools.
const (
	CronCreateToolName     = "cron_create"
	CronDeleteToolName     = "cron_delete"
	CronListToolName       = "cron_list"
	ScheduleWakeupToolName = "schedule_wakeup"
)

// IsSessionCronTool reports whether name is one of the session cron tools.
func IsSessionCronTool(name string) bool {
	switch name {
	case CronCreateToolName, CronDeleteToolName, CronListToolName, ScheduleWakeupToolName:
		return true
	}
	return false
}

// Wakeup delay bounds, in seconds.
const (
	MinWakeupSeconds = 60
	MaxWakeupSeconds = 3600
)

// cronBase resolves the scheduler at call time so the tools can be registered
// before the service exists.
type cronBase struct {
	// permissions gates the side-effecting tools (cron_create, schedule_wakeup);
	// nil only in tests that do not exercise approval.
	permissions permission.Service
	// svc overrides sessioncron.Default (tests).
	svc func() *sessioncron.Service
	now func() time.Time
}

func (b cronBase) service() *sessioncron.Service {
	if b.svc != nil {
		return b.svc()
	}
	return sessioncron.Default()
}

func (b cronBase) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// requestScheduling asks the permission service to approve scheduling prompt.
// Scheduling is side-effecting (it later makes the agent act without a user
// message), so it goes through the same service as other mutating tools and
// follows its auto-approve / yolo / per-session settings. It returns an error
// response when the request is denied.
func (b cronBase) requestScheduling(ctx context.Context, sessionID, toolName, action, schedule string, params any, prompt string) *ToolResponse {
	if b.permissions == nil {
		return nil
	}
	p := strings.Join(strings.Fields(prompt), " ")
	if len(p) > 300 {
		p = p[:297] + "..."
	}
	wd, _ := os.Getwd()
	granted := b.permissions.RequestWithContext(ctx, permission.CreatePermissionRequest{
		SessionID:   sessionID,
		Path:        wd,
		ToolName:    toolName,
		Action:      action,
		Description: fmt.Sprintf("Schedule a task in this session (%s): %s", schedule, p),
		Params:      params,
	})
	if !granted {
		r := NewTextErrorResponse("permission denied: the user did not approve scheduling this task")
		return &r
	}
	return nil
}

func formatJobLine(j sessioncron.Job) string {
	kind := "one-shot"
	if j.Recurring {
		kind = "recurring"
	}
	line := fmt.Sprintf("%s  %s (%s)  next fire %s", j.ID, j.Schedule, kind, j.NextFire.Local().Format("2006-01-02 15:04:05 MST"))
	if !j.ExpiresAt.IsZero() {
		line += "  expires " + j.ExpiresAt.Local().Format("2006-01-02 15:04 MST")
	}
	p := strings.Join(strings.Fields(j.Prompt), " ")
	if len(p) > 120 {
		p = p[:117] + "..."
	}
	return line + "\n    task: " + p
}

// ---- cron_create ----

type cronCreateTool struct{ cronBase }

// NewCronCreateTool creates the cron_create tool.
func NewCronCreateTool(permissions permission.Service) BaseTool {
	return &cronCreateTool{cronBase{permissions: permissions}}
}

// CronCreateParams is the input of cron_create.
type CronCreateParams struct {
	Cron      string `json:"cron"`
	Prompt    string `json:"prompt"`
	Recurring *bool  `json:"recurring,omitempty"`
}

func (t *cronCreateTool) Info() ToolInfo {
	return ToolInfo{
		Name: CronCreateToolName,
		Description: `Schedules a prompt to be run later in THIS chat session, once or on a recurring schedule.

"cron" is a standard 5-field expression (minute hour day-of-month month day-of-week) in the user's LOCAL time zone, for example "*/5 * * * *" (every 5 minutes), "0 9 * * 1-5" (weekdays at 9:00) or "30 14 28 2 *" (one time, Feb 28 at 14:30). It must match a time within the next year. Set recurring=false for a one-shot job that runs once and is then deleted; recurring jobs (the default) run repeatedly and expire automatically 7 days after creation (they fire one last time).

When the job fires, the session receives a harness notice with your prompt and you carry out the task as a new turn. Jobs fire ONLY while the session is idle: if you or the user are busy when one is due, it waits until the session is idle and then fires once (missed runs are not repeated). Do not pick :00 or :30 minutes for requests that are only approximate ("around 9", "every hour"): many people choose those and the load piles up; use an off-minute such as 7 or 53 instead, unless the user asked for an exact time.

Scheduling asks the user for permission like other side-effecting tools. A job created while a scheduled job's turn is running belongs to that job's chain: at most 50 follow-ups in a row, and it never outlives the 7 days counted from the job the user started.

Jobs live in this Pando process only and are lost when Pando exits. For jobs that must survive restarts the user configures CronJobs instead. After creating a job, tell the user its id and schedule so they can ask to cancel it (cron_delete). A session holds at most 20 jobs.`,
		Parameters: map[string]any{
			"cron": map[string]any{
				"type":        "string",
				"description": "5-field cron expression in local time, e.g. \"*/10 * * * *\".",
			},
			"prompt": map[string]any{
				"type":        "string",
				"description": "What to do when the job fires. Write it as a self-contained instruction.",
			},
			"recurring": map[string]any{
				"type":        "boolean",
				"description": "true (default): repeat on the schedule until deleted or 7 days pass. false: run once at the next match, then delete.",
			},
		},
		Required: []string{"cron", "prompt"},
	}
}

func (t *cronCreateTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var p CronCreateParams
	if err := DecodeToolInput(call.Input, &p); err != nil {
		return NewTextErrorResponse("invalid input: " + err.Error()), nil
	}
	svc := t.service()
	if svc == nil {
		return NewTextErrorResponse("session cron is not available in this runtime"), nil
	}
	sessionID, _ := GetContextValues(ctx)
	if sessionID == "" {
		return NewTextErrorResponse("no active session"), nil
	}
	recurring := true
	if p.Recurring != nil {
		recurring = *p.Recurring
	}
	if denied := t.requestScheduling(ctx, sessionID, CronCreateToolName, "schedule", p.Cron, p, p.Prompt); denied != nil {
		return *denied, nil
	}
	job, err := svc.Create(sessioncron.CreateParams{
		SessionID: sessionID,
		Cron:      p.Cron,
		Prompt:    p.Prompt,
		Recurring: recurring,
		Chain:     sessioncron.ChainFromContext(ctx),
	})
	if err != nil {
		return NewTextErrorResponse(err.Error()), nil
	}
	return NewTextResponse(createdMessage(job)), nil
}

func createdMessage(job sessioncron.Job) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Scheduled job %s: %s.\n", job.ID, job.Schedule)
	fmt.Fprintf(&b, "Next fire: %s (it only fires while this session is idle).\n", job.NextFire.Local().Format("2006-01-02 15:04:05 MST"))
	if job.Recurring {
		fmt.Fprintf(&b, "Recurring; auto-expires %s. ", job.ExpiresAt.Local().Format("2006-01-02 15:04 MST"))
	} else {
		b.WriteString("One-shot; deleted after it fires. ")
	}
	b.WriteString("Session-only: lost if Pando exits. Tell the user the id so they can cancel it.")
	return b.String()
}

// ---- cron_delete ----

type cronDeleteTool struct{ cronBase }

// NewCronDeleteTool creates the cron_delete tool.
func NewCronDeleteTool() BaseTool { return &cronDeleteTool{} }

// CronDeleteParams is the input of cron_delete.
type CronDeleteParams struct {
	ID string `json:"id"`
}

func (t *cronDeleteTool) Info() ToolInfo {
	return ToolInfo{
		Name:        CronDeleteToolName,
		Description: "Cancels a scheduled job of this session by id (as returned by cron_create, schedule_wakeup or cron_list). Only this session's jobs can be deleted.",
		Parameters: map[string]any{
			"id": map[string]any{"type": "string", "description": "The job id."},
		},
		Required: []string{"id"},
	}
}

func (t *cronDeleteTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var p CronDeleteParams
	if err := DecodeToolInput(call.Input, &p); err != nil {
		return NewTextErrorResponse("invalid input: " + err.Error()), nil
	}
	svc := t.service()
	if svc == nil {
		return NewTextErrorResponse("session cron is not available in this runtime"), nil
	}
	sessionID, _ := GetContextValues(ctx)
	if sessionID == "" {
		return NewTextErrorResponse("no active session"), nil
	}
	id := strings.TrimSpace(p.ID)
	if id == "" {
		return NewTextErrorResponse("id is required"), nil
	}
	if !svc.Delete(sessionID, id) {
		return NewTextErrorResponse(fmt.Sprintf("no scheduled job %q in this session (use cron_list to see them)", id)), nil
	}
	return NewTextResponse(fmt.Sprintf("Deleted scheduled job %s.", id)), nil
}

// ---- cron_list ----

type cronListTool struct{ cronBase }

// NewCronListTool creates the cron_list tool.
func NewCronListTool() BaseTool { return &cronListTool{} }

func (t *cronListTool) Info() ToolInfo {
	return ToolInfo{
		Name:        CronListToolName,
		Description: "Lists the scheduled jobs of this session with id, schedule and next fire time. Other sessions' jobs are never shown.",
		Parameters:  map[string]any{},
		Required:    []string{},
	}
}

func (t *cronListTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	svc := t.service()
	if svc == nil {
		return NewTextErrorResponse("session cron is not available in this runtime"), nil
	}
	sessionID, _ := GetContextValues(ctx)
	if sessionID == "" {
		return NewTextErrorResponse("no active session"), nil
	}
	jobs := svc.List(sessionID)
	if len(jobs) == 0 {
		return NewTextResponse("No scheduled jobs in this session."), nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d scheduled job(s) in this session (local time):\n", len(jobs))
	for _, j := range jobs {
		b.WriteString(formatJobLine(j))
		b.WriteString("\n")
	}
	return NewTextResponse(strings.TrimRight(b.String(), "\n")), nil
}

// ---- schedule_wakeup ----

type scheduleWakeupTool struct{ cronBase }

// NewScheduleWakeupTool creates the schedule_wakeup tool.
func NewScheduleWakeupTool(permissions permission.Service) BaseTool {
	return &scheduleWakeupTool{cronBase{permissions: permissions}}
}

// ScheduleWakeupParams is the input of schedule_wakeup.
type ScheduleWakeupParams struct {
	DelaySeconds int    `json:"delay_seconds"`
	Prompt       string `json:"prompt"`
	Reason       string `json:"reason,omitempty"`
}

func (t *scheduleWakeupTool) Info() ToolInfo {
	return ToolInfo{
		Name: ScheduleWakeupToolName,
		Description: `Wakes you up once, delay_seconds from now, with "prompt" as a new turn in this session. Use it to pace yourself when you are waiting for something (a build, a deploy, a long job) and want to check back instead of polling.

delay_seconds is clamped to 60-3600. Avoid landing exactly on a :00 or :30 minute when the timing is only approximate. The wakeup fires ONLY while the session is idle (if the user is busy with you it waits), it is one-shot, and it is lost if Pando exits. Give a short "reason" so the user understands why you are waiting. To repeat on a schedule use cron_create instead. Tell the user the job id.`,
		Parameters: map[string]any{
			"delay_seconds": map[string]any{
				"type":        "integer",
				"description": "Seconds from now (clamped to 60-3600).",
			},
			"prompt": map[string]any{
				"type":        "string",
				"description": "What to do when woken. Self-contained instruction.",
			},
			"reason": map[string]any{
				"type":        "string",
				"description": "Why you are waiting (shown to the user).",
			},
		},
		Required: []string{"delay_seconds", "prompt"},
	}
}

func (t *scheduleWakeupTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var p ScheduleWakeupParams
	if err := DecodeToolInput(call.Input, &p); err != nil {
		return NewTextErrorResponse("invalid input: " + err.Error()), nil
	}
	svc := t.service()
	if svc == nil {
		return NewTextErrorResponse("session cron is not available in this runtime"), nil
	}
	sessionID, _ := GetContextValues(ctx)
	if sessionID == "" {
		return NewTextErrorResponse("no active session"), nil
	}
	delay := p.DelaySeconds
	clamped := ""
	if delay < MinWakeupSeconds {
		delay, clamped = MinWakeupSeconds, " (raised to the 60 s minimum)"
	} else if delay > MaxWakeupSeconds {
		delay, clamped = MaxWakeupSeconds, " (lowered to the 3600 s maximum)"
	}
	if denied := t.requestScheduling(ctx, sessionID, ScheduleWakeupToolName, "schedule", fmt.Sprintf("once in %d s", delay), p, p.Prompt); denied != nil {
		return *denied, nil
	}
	job, err := svc.Create(sessioncron.CreateParams{
		SessionID: sessionID,
		At:        t.clock().Add(time.Duration(delay) * time.Second),
		Prompt:    p.Prompt,
		Reason:    p.Reason,
		Chain:     sessioncron.ChainFromContext(ctx),
	})
	if err != nil {
		return NewTextErrorResponse(err.Error()), nil
	}
	return NewTextResponse(fmt.Sprintf("Wakeup %s scheduled in %d s%s: %s. Next fire: %s (only while the session is idle; one-shot; lost if Pando exits). Tell the user the id.",
		job.ID, delay, clamped, job.Schedule, job.NextFire.Local().Format("2006-01-02 15:04:05 MST"))), nil
}
