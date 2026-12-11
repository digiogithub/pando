package agent

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/mesnada/orchestrator"
	"github.com/digiogithub/pando/pkg/mesnada/models"
)

// SubagentInfo describes a delegated task or background job spawned by a
// session, as listed in the compaction summary.
type SubagentInfo struct {
	ID      string
	Status  string
	Purpose string
	// Active is true for running/pending/idle work; finished entries are
	// listed only briefly.
	Active bool
}

// SubagentLister returns the subagent tasks and background jobs of a session.
type SubagentLister func(sessionID string) []SubagentInfo

var (
	subagentListerMu sync.RWMutex
	subagentListers  []SubagentLister
)

// RegisterSubagentLister adds a source of subagent/background-job information
// for compaction summaries. Wire it once at start-up
// (see SubagentListerFromOrchestrator).
func RegisterSubagentLister(l SubagentLister) {
	if l == nil {
		return
	}
	subagentListerMu.Lock()
	subagentListers = append(subagentListers, l)
	subagentListerMu.Unlock()
}

// SubagentListerFromOrchestrator lists the mesnada tasks whose parent is the session.
func SubagentListerFromOrchestrator(o *orchestrator.Orchestrator) SubagentLister {
	return func(sessionID string) []SubagentInfo {
		if o == nil {
			return nil
		}
		tasks, err := o.ListByParentSession(sessionID)
		if err != nil {
			return nil
		}
		return subagentInfosFromTasks(tasks)
	}
}

func subagentInfosFromTasks(tasks []*models.Task) []SubagentInfo {
	out := make([]SubagentInfo, 0, len(tasks))
	for _, t := range tasks {
		if t == nil {
			continue
		}
		out = append(out, SubagentInfo{
			ID:      t.ID,
			Status:  string(t.Status),
			Purpose: taskPurpose(t.Prompt),
			Active:  !t.IsTerminal() || t.Status == models.TaskStatusPaused,
		})
	}
	return out
}

func taskPurpose(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	if i := strings.IndexByte(prompt, '\n'); i >= 0 {
		prompt = prompt[:i]
	}
	return truncateForNotice(prompt, 100)
}

const (
	maxSubagentsListed       = 20
	maxFinishedSubagentsKept = 5
)

// formatSubagentsSection renders the <subagents> block for a compaction
// summary, or "" when there is nothing to track. Ids are preserved verbatim.
func formatSubagentsSection(infos []SubagentInfo) string {
	if len(infos) == 0 {
		return ""
	}
	var active, done []SubagentInfo
	for _, in := range infos {
		if in.Active {
			active = append(active, in)
		} else {
			done = append(done, in)
		}
	}
	sort.SliceStable(active, func(i, j int) bool { return active[i].ID < active[j].ID })
	if len(done) > maxFinishedSubagentsKept {
		done = done[len(done)-maxFinishedSubagentsKept:]
	}
	list := append(active, done...)
	if len(list) > maxSubagentsListed {
		list = list[:maxSubagentsListed]
	}
	var b strings.Builder
	b.WriteString("<subagents>\n")
	for _, in := range list {
		fmt.Fprintf(&b, "- %s [%s] %s\n", in.ID, in.Status, in.Purpose)
	}
	b.WriteString("</subagents>")
	return b.String()
}

func (a *agent) subagentsSection(sessionID string) string {
	subagentListerMu.RLock()
	listers := append([]SubagentLister(nil), subagentListers...)
	subagentListerMu.RUnlock()
	var all []SubagentInfo
	for _, l := range listers {
		all = append(all, l(sessionID)...)
	}
	return formatSubagentsSection(all)
}
