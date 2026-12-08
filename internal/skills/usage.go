package skills

import (
	"context"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/db"
)

// Activation sources recorded in skill_activations.
const (
	SourceAuto = "auto" // keyword auto-activation (when-to-use)
	SourceTool = "tool" // loaded by the model through the skill tool
	SourceUser = "user" // explicit user invocation
)

// UsageRecorder persists which skills were used in which session. A nil
// recorder is valid wherever one is accepted: use RecordActivation, which is
// nil-safe, instead of calling the interface directly on a possibly nil value.
type UsageRecorder interface {
	RecordActivation(ctx context.Context, sessionID, skillName, source string)
}

// RecordActivation records an activation on r when r is not nil.
func RecordActivation(ctx context.Context, r UsageRecorder, sessionID, skillName, source string) {
	if r == nil {
		return
	}
	r.RecordActivation(ctx, sessionID, skillName, source)
}

// ActivationStore is the part of the database layer the recorder needs.
type ActivationStore interface {
	InsertSkillActivation(ctx context.Context, arg db.InsertSkillActivationParams) error
}

type dbRecorder struct{ store ActivationStore }

// NewDBRecorder returns a recorder writing to the skill_activations table.
// Writes are idempotent per (session, skill, source) and never fail the caller:
// errors are logged at debug level. It returns nil for a nil store.
func NewDBRecorder(store ActivationStore) UsageRecorder {
	if store == nil {
		return nil
	}
	return &dbRecorder{store: store}
}

func (r *dbRecorder) RecordActivation(ctx context.Context, sessionID, skillName, source string) {
	sessionID = strings.TrimSpace(sessionID)
	skillName = strings.TrimSpace(skillName)
	if r == nil || r.store == nil || sessionID == "" || skillName == "" {
		return
	}
	if source == "" {
		source = SourceAuto
	}
	// Detach from cancellation: an activation must be persisted even when the
	// run that triggered it is being cancelled.
	if err := r.store.InsertSkillActivation(context.WithoutCancel(ctx), db.InsertSkillActivationParams{
		SessionID: sessionID, SkillName: skillName, Source: source,
	}); err != nil {
		slog.Debug("skills: record activation failed", "skill", skillName, "session_id", sessionID, "err", err)
	}
}

// UnusedWindow is the period without activations after which a skill is
// reported as unused.
const UnusedWindow = 30 * 24 * time.Hour

// UsageRow is the usage summary of one discovered skill.
type UsageRow struct {
	Name        string    `json:"name"`
	Sessions    int64     `json:"sessions"`
	EvalCount   int64     `json:"eval_count"`
	SuccessRate float64   `json:"success_rate"`
	LastUsed    time.Time `json:"last_used,omitempty"`
	// NeverUsed is true when no session ever activated the skill.
	NeverUsed bool `json:"never_used"`
	// Stale is true when the skill was never used or not within UnusedWindow.
	Stale bool `json:"stale"`
}

// BuildUsageRows joins the discovered skill names with the persisted stats.
// Stats of skills that are no longer discovered are kept too, so history is not
// hidden by a rename or a removal. Rows are sorted by name.
func BuildUsageRows(discovered []string, stats []db.SkillStat, now time.Time) []UsageRow {
	byName := make(map[string]db.SkillStat, len(stats))
	for _, st := range stats {
		byName[st.SkillName] = st
	}
	names := make(map[string]struct{}, len(discovered)+len(stats))
	for _, n := range discovered {
		names[n] = struct{}{}
	}
	for n := range byName {
		names[n] = struct{}{}
	}
	rows := make([]UsageRow, 0, len(names))
	for n := range names {
		st, used := byName[n]
		row := UsageRow{Name: n, Sessions: st.Sessions, EvalCount: st.EvalCount, NeverUsed: !used || st.Sessions == 0}
		if st.EvalCount > 0 {
			row.SuccessRate = st.RewardTotal / float64(st.EvalCount)
		}
		if st.LastUsedAt > 0 {
			row.LastUsed = time.Unix(st.LastUsedAt, 0)
		}
		row.Stale = row.NeverUsed || now.Sub(row.LastUsed) > UnusedWindow
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	return rows
}
