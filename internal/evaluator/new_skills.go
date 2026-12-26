package evaluator

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/digiogithub/pando/internal/skills"
)

// Lesson recurrence and promotion to new SKILL.md proposals.
//
// The judge yields at most a 1-2 line rule per session. When the same lesson
// (same task type, word-overlapping rule text, see duplicateRule) comes back
// from the judge in NewSkillMinSessions distinct sessions, the cluster is
// promoted into one pending new_skill proposal: a complete SKILL.md composed
// deterministically from the clustered lessons and the judge's key points. No
// extra LLM call is made; the proposal is applied by a human with
// `pando skills apply`.

const (
	// defaultNewSkillMinSessions is how many distinct judged sessions must
	// yield the same lesson before it is proposed as a SKILL.md.
	defaultNewSkillMinSessions = 3
	// recurrencesFileName holds the clusters, next to the learned rules (the
	// rule reader ignores dot files).
	recurrencesFileName = ".recurrences.json"
	maxClusterLessons   = 6
	maxClusterPoints    = 8
	maxClusterSessions  = 50
)

// lessonCluster is the recurrence record of one learned rule.
type lessonCluster struct {
	TaskType  string   `json:"task_type"`
	Title     string   `json:"title"`
	Sessions  []string `json:"sessions"`
	Lessons   []string `json:"lessons"`
	KeyPoints []string `json:"key_points,omitempty"`
	// Proposal is the new_skill proposal id once the cluster was promoted.
	Proposal string `json:"proposal,omitempty"`
}

func (s *EvaluatorService) newSkillMinSessions() int {
	if s.cfg.NewSkillMinSessions != 0 {
		return s.cfg.NewSkillMinSessions
	}
	return defaultNewSkillMinSessions
}

func recurrencesPath(wd string) string {
	return filepath.Join(LearnedSkillsDir(wd), recurrencesFileName)
}

func readClusters(wd string) map[string]*lessonCluster {
	out := map[string]*lessonCluster{}
	raw, err := os.ReadFile(recurrencesPath(wd))
	if err != nil {
		return out
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		slog.Warn("evaluator: unreadable lesson recurrences, starting over", "err", err)
		return map[string]*lessonCluster{}
	}
	return out
}

func writeClusters(wd string, clusters map[string]*lessonCluster) error {
	data, err := json.MarshalIndent(clusters, "", "  ")
	if err != nil {
		return err
	}
	dir := LearnedSkillsDir(wd)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".recurrences-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, recurrencesPath(wd))
}

func appendDistinct(list []string, v string, max int) []string {
	v = strings.TrimSpace(v)
	if v == "" || len(list) >= max {
		return list
	}
	for _, x := range list {
		if strings.EqualFold(x, v) {
			return list
		}
	}
	return append(list, v)
}

func sameTaskType(a, b string) bool {
	return a == b || a == "general" || b == "general" || a == "" || b == ""
}

// recordLessonRecurrence records that the judge produced the lesson of rule
// (just created, or the existing rule it duplicates) in sessionID, and promotes
// the cluster into a new_skill proposal once it reached the threshold. A
// rejected rule never accumulates: the human already said no.
func (s *EvaluatorService) recordLessonRecurrence(wd string, rule SkillFile, out *JudgeOutput, sessionID, model string) {
	threshold := s.newSkillMinSessions()
	if threshold < 0 || wd == "" || rule.ID == "" || rule.Status == SkillStatusRejected {
		return
	}
	taskType := out.TaskType
	if taskType == "" {
		taskType = "general"
	}
	if !sameTaskType(rule.TaskType, taskType) {
		return
	}
	s.skillFileMu.Lock()
	defer s.skillFileMu.Unlock()
	clusters := readClusters(wd)
	c := clusters[rule.ID]
	if c == nil {
		c = &lessonCluster{TaskType: rule.TaskType, Title: rule.Title}
		if rule.SourceSession != "" {
			c.Sessions = []string{rule.SourceSession}
		}
		c.Lessons = appendDistinct(nil, rule.Content, maxClusterLessons)
		clusters[rule.ID] = c
	}
	if sessionID != "" && len(c.Sessions) < maxClusterSessions {
		c.Sessions = appendDistinct(c.Sessions, sessionID, maxClusterSessions)
	}
	c.Lessons = appendDistinct(c.Lessons, out.NewSkill, maxClusterLessons)
	for _, kp := range out.KeyPoints {
		c.KeyPoints = appendDistinct(c.KeyPoints, kp, maxClusterPoints)
	}
	if c.Proposal == "" && len(c.Sessions) >= max(threshold, 1) {
		if id, err := s.promoteCluster(wd, rule.ID, c, sessionID, model, out.Confidence); err != nil {
			slog.Info("evaluator: lesson cluster not promoted", "rule", rule.ID, "err", err)
		} else {
			c.Proposal = id
			slog.Info("evaluator: recurring lesson proposed as a new skill", "rule", rule.ID, "proposal", id, "sessions", len(c.Sessions))
		}
	}
	if err := writeClusters(wd, clusters); err != nil {
		slog.Warn("evaluator: write lesson recurrences failed", "err", err)
	}
}

// promoteCluster writes the pending new_skill proposal of a cluster.
func (s *EvaluatorService) promoteCluster(wd, ruleID string, c *lessonCluster, sessionID, model string, confidence float64) (string, error) {
	title := c.Title
	if title == "" && len(c.Lessons) > 0 {
		title = skillTitle(c.Lessons[0])
	}
	name := skills.SkillNameFrom(c.TaskType + " " + strings.TrimSuffix(title, "..."))
	if len(name) > 48 {
		name = strings.Trim(name[:48], "-")
	}
	if !skills.ValidSkillName(name) {
		return "", fmt.Errorf("cannot derive a skill name from %q", title)
	}
	req := skills.NewSkillRequest{
		Name:          name,
		Description:   clusterDescription(title, c),
		WhenToUse:     clusterTrigger(c),
		Body:          clusterBody(title, c),
		Rationale:     fmt.Sprintf("The judge produced this lesson (learned rule %s) in %d sessions of task type %q.", ruleID, len(c.Sessions), c.TaskType),
		Origin:        skills.OriginJudge,
		SourceSession: sessionID,
		Model:         model,
		Confidence:    confidence,
	}
	p, err := skills.NewProposalManager(wd, "").ProposeNewSkill(req)
	if err != nil {
		if errors.Is(err, skills.ErrRejectedBefore) {
			return "rejected", nil // remember: never propose it again
		}
		return "", err
	}
	return p.ID, nil
}

func clusterDescription(title string, c *lessonCluster) string {
	d := strings.TrimSuffix(strings.TrimSpace(title), ".")
	if c.TaskType != "" && c.TaskType != "general" {
		d = fmt.Sprintf("%s (%s tasks)", d, c.TaskType)
	}
	return d + ". Learned from repeated evaluated sessions."
}

// clusterTrigger returns a when-to-use trigger made of the two most frequent
// significant words of the lessons (both must appear in the prompt), or ""
// when the lessons are too short to derive one.
func clusterTrigger(c *lessonCluster) string {
	freq := map[string]int{}
	for _, l := range c.Lessons {
		seen := map[string]bool{}
		for _, w := range tokenizeSkill(l) {
			if !seen[w] {
				freq[w]++
				seen[w] = true
			}
		}
	}
	words := make([]string, 0, len(freq))
	for w := range freq {
		words = append(words, w)
	}
	sort.Slice(words, func(i, j int) bool {
		if freq[words[i]] != freq[words[j]] {
			return freq[words[i]] > freq[words[j]]
		}
		return words[i] < words[j]
	})
	if len(words) < 2 {
		return ""
	}
	return words[0] + " " + words[1]
}

func clusterBody(title string, c *lessonCluster) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", strings.TrimSuffix(title, "..."))
	fmt.Fprintf(&b, "Proposed by the evaluator after the same lesson recurred in %d evaluated sessions", len(c.Sessions))
	if c.TaskType != "" {
		fmt.Fprintf(&b, " (task type: %s)", c.TaskType)
	}
	b.WriteString(". Review and edit before applying.\n\n## Rules\n\n")
	for _, l := range c.Lessons {
		fmt.Fprintf(&b, "- %s\n", strings.Join(strings.Fields(l), " "))
	}
	if len(c.KeyPoints) > 0 {
		b.WriteString("\n## Observed in the evaluated sessions\n\n")
		for _, kp := range c.KeyPoints {
			fmt.Fprintf(&b, "- %s\n", strings.Join(strings.Fields(kp), " "))
		}
	}
	return b.String()
}
