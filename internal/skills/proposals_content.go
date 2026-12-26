package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aymanbagabas/go-udiff"
	"gopkg.in/yaml.v3"
)

// Whole-file proposals: new SKILL.md files (new_skill) and retirements of
// learned rules (retire). Like patches they are pending files a human applies
// with `pando skills apply`; nothing is written into a skill or rule before.
// They live in the project store only (<workDir>/.pando/skills/proposals).

const (
	// maxNewSkillBytes bounds the SKILL.md written by a new_skill proposal.
	maxNewSkillBytes = 24 * 1024
	// maxSkillDescription is the Claude-compatible description limit.
	maxSkillDescription = 1024
	// seenFileName stores when the user last acknowledged pending proposals.
	seenFileName = ".seen"
)

var skillNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// ValidSkillName reports whether name is a kebab-case skill name (<= 64 chars).
func ValidSkillName(name string) bool {
	return skillNameRe.MatchString(name) && !strings.HasSuffix(name, "-")
}

// SkillNameFrom turns free text into a kebab-case skill name.
func SkillNameFrom(s string) string {
	n := slug(s)
	if len(n) > 64 {
		n = strings.Trim(n[:64], "-")
	}
	return n
}

// NewSkillRequest asks for a proposal that creates a new SKILL.md.
type NewSkillRequest struct {
	Name        string
	Description string
	WhenToUse   string
	// Body is the procedure (markdown) placed after the front matter.
	Body          string
	Rationale     string
	Origin        string
	SourceSession string
	Model         string
	Confidence    float64
}

// ContentRequest asks for a whole-file replacement proposal (retire).
type ContentRequest struct {
	Kind string
	// Target names what is changed (the learned rule id for retire).
	Target        string
	Path          string
	NewContent    string
	Rationale     string
	Origin        string
	SourceSession string
	Model         string
	Confidence    float64
}

// newSkillFrontMatter is the front matter of a proposed SKILL.md.
type newSkillFrontMatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	WhenToUse   string `yaml:"when-to-use,omitempty"`
}

// RenderSkillMD renders a complete SKILL.md from its parts.
func RenderSkillMD(name, description, whenToUse, body string) string {
	fm, _ := yaml.Marshal(newSkillFrontMatter{
		Name:        name,
		Description: strings.Join(strings.Fields(description), " "),
		WhenToUse:   strings.Join(strings.Fields(whenToUse), " "),
	})
	var b strings.Builder
	b.WriteString("---\n")
	b.Write(fm)
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(body))
	b.WriteString("\n")
	return b.String()
}

// secretPatterns catch obvious credentials so a proposal never persists them.
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(sk|ghp|gho|ghs|xox[abp])[-_][A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`(?i)\b(api[_-]?key|secret|password|token)\s*[:=]\s*["']?[A-Za-z0-9_\-/+]{16,}`),
}

func checkNoSecrets(text string) error {
	for _, re := range secretPatterns {
		if re.MatchString(text) {
			return errors.New("proposal: the text looks like it contains a credential; refusing to store it")
		}
	}
	return nil
}

// newSkillPath is where a new project skill is created.
func (m *ProposalManager) newSkillPath(name string) string {
	return filepath.Join(m.projectRoot(), name, SkillFileName)
}

// rootFor returns the skills root (proposals + ledger) of a proposal target,
// validating it for the proposal kind.
func (m *ProposalManager) rootFor(kind, path string) (string, error) {
	switch kind {
	case KindNewSkill:
		root := m.projectRoot()
		if root == "" || !within(path, root) || filepath.Base(path) != SkillFileName {
			return "", fmt.Errorf("%w: %s is not a new project skill path", ErrNotPatchable, path)
		}
		dir := filepath.Dir(path)
		if filepath.Dir(dir) != filepath.Clean(root) {
			return "", fmt.Errorf("%w: new skills live directly under %s", ErrNotPatchable, root)
		}
		switch filepath.Base(dir) {
		case "learned", proposalsDirName:
			return "", fmt.Errorf("%w: reserved directory", ErrNotPatchable)
		}
		return root, nil
	case KindRetire:
		root := m.projectRoot()
		learned := filepath.Join(root, "learned")
		if root == "" || !within(path, learned) || filepath.Ext(path) != ".md" || filepath.Dir(path) != learned {
			return "", fmt.Errorf("%w: %s is not a learned rule", ErrNotPatchable, path)
		}
		return root, nil
	default:
		return m.Classify(path)
	}
}

// ProposeNewSkill validates a new SKILL.md and writes it as a pending proposal.
// A pending new_skill proposal with the same name is returned instead of a
// duplicate; an identical one rejected before is refused.
func (m *ProposalManager) ProposeNewSkill(req NewSkillRequest) (*Proposal, error) {
	name := strings.TrimSpace(req.Name)
	if !ValidSkillName(name) {
		return nil, fmt.Errorf("proposal: skill name %q must be kebab-case (a-z, 0-9, -), at most 64 chars", name)
	}
	desc := strings.TrimSpace(req.Description)
	if desc == "" {
		return nil, errors.New("proposal: description is required")
	}
	if len(desc) > maxSkillDescription {
		return nil, fmt.Errorf("proposal: description longer than %d chars", maxSkillDescription)
	}
	if strings.TrimSpace(req.Body) == "" {
		return nil, errors.New("proposal: the skill body (procedure) is empty")
	}
	content := RenderSkillMD(name, desc, req.WhenToUse, req.Body)
	if len(content) > maxNewSkillBytes {
		return nil, fmt.Errorf("proposal: SKILL.md larger than %d bytes", maxNewSkillBytes)
	}
	if err := checkNoSecrets(content); err != nil {
		return nil, err
	}
	parsed, err := ParseSkillContent(content, name)
	if err != nil {
		return nil, fmt.Errorf("proposal: %w", err)
	}
	if parsed.Metadata.Name != name {
		return nil, errors.New("proposal: front matter name mismatch")
	}
	path := m.newSkillPath(name)
	root, err := m.rootFor(KindNewSkill, path)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err == nil {
		return nil, fmt.Errorf("proposal: skill %q already exists at %s; propose a patch instead", name, path)
	}
	if existing, err := m.List(ProposalPending); err == nil {
		for i := range existing {
			if existing[i].Kind == KindNewSkill && existing[i].Skill == name {
				return &existing[i], nil
			}
		}
	}
	return m.writeContentProposal(root, KindNewSkill, name, path, "", "", content, req.Rationale,
		req.Origin, req.SourceSession, req.Model, req.Confidence)
}

// ProposeContent writes a whole-file replacement proposal (retire). A pending
// proposal of the same kind for the same path is returned instead of a
// duplicate; one rejected for the same file content is refused.
func (m *ProposalManager) ProposeContent(req ContentRequest) (*Proposal, error) {
	if req.Kind != KindRetire {
		return nil, fmt.Errorf("proposal: unsupported content kind %q", req.Kind)
	}
	root, err := m.rootFor(req.Kind, req.Path)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(req.Path)
	if err != nil {
		return nil, fmt.Errorf("proposal: read target: %w", err)
	}
	if string(raw) == req.NewContent {
		return nil, errors.New("proposal: no change")
	}
	base := sha256Hex(raw)
	all, _ := m.List("")
	for i := range all {
		p := &all[i]
		if p.Kind != req.Kind || p.SkillPath != req.Path {
			continue
		}
		if p.Status == ProposalPending {
			return p, nil
		}
		if p.Status == ProposalRejected && p.BaseSHA256 == base {
			return nil, ErrRejectedBefore
		}
	}
	return m.writeContentProposal(root, req.Kind, req.Target, req.Path, base, string(raw), req.NewContent,
		req.Rationale, req.Origin, req.SourceSession, req.Model, req.Confidence)
}

func (m *ProposalManager) writeContentProposal(root, kind, target, path, base, before, after, rationale, origin, session, model string, confidence float64) (*Proposal, error) {
	id := kind + "-" + slug(target) + "-" + sha256Hex([]byte(kind + "\x00" + path + "\x00" + base + "\x00" + after))[:8]
	proposalMu.Lock()
	defer proposalMu.Unlock()
	file := filepath.Join(root, proposalsDirName, id+".md")
	if existing, err := m.load(file); err == nil {
		switch existing.Status {
		case ProposalPending:
			return existing, nil
		case ProposalRejected:
			return nil, ErrRejectedBefore
		}
	}
	label := target
	if kind == KindNewSkill {
		label = target + "/" + SkillFileName
	}
	fromName := "a/" + label
	if before == "" {
		fromName = "/dev/null"
	}
	p := &Proposal{
		ID: id, Kind: kind, Skill: target, SkillPath: path, BaseSHA256: base,
		Status: ProposalPending, Origin: orDefault(origin, OriginUser), SourceSession: session,
		Model: model, Confidence: confidence, Created: m.clock(),
		Rationale: strings.TrimSpace(rationale), NewContent: after,
		Diff: udiff.Unified(fromName, "b/"+label, before, after),
		Path: file,
	}
	if err := writeProposal(p); err != nil {
		return nil, err
	}
	return p, nil
}

// applyContentLocked applies a new_skill or retire proposal. proposalMu is held.
func (m *ProposalManager) applyContentLocked(p *Proposal, actor string) (*LedgerEntry, error) {
	root, err := m.rootFor(p.Kind, p.SkillPath)
	if err != nil {
		return nil, err
	}
	var before []byte
	mode := os.FileMode(0o644)
	switch p.Kind {
	case KindNewSkill:
		if _, err := os.Stat(p.SkillPath); err == nil {
			_ = m.setStatus(p, ProposalStale)
			return nil, fmt.Errorf("%w: %s already exists", ErrStale, p.SkillPath)
		}
		if _, err := ParseSkillContent(p.NewContent, p.Skill); err != nil {
			return nil, err
		}
	default:
		raw, err := os.ReadFile(p.SkillPath)
		if err != nil {
			_ = m.setStatus(p, ProposalStale)
			return nil, fmt.Errorf("%w: %v", ErrStale, err)
		}
		if sha256Hex(raw) != p.BaseSHA256 {
			_ = m.setStatus(p, ProposalStale)
			return nil, ErrStale
		}
		before = raw
		if info, err := os.Stat(p.SkillPath); err == nil {
			mode = info.Mode().Perm()
		}
	}
	beforeSHA := ""
	if before != nil {
		beforeSHA = sha256Hex(before)
	}
	now := m.clock()
	entry := LedgerEntry{
		ID: newLedgerID(now), Kind: p.Kind, Timestamp: now.Format(time.RFC3339), Actor: orDefault(actor, "user"),
		Origin: p.Origin, Action: LedgerApply, Skill: p.Skill, SkillPath: p.SkillPath, ProposalID: p.ID,
		SourceSession: p.SourceSession, BeforeSHA256: beforeSHA, AfterSHA256: sha256Hex([]byte(p.NewContent)),
		BeforeContent: string(before),
	}
	if err := appendLedger(root, entry); err != nil {
		return nil, fmt.Errorf("write ledger: %w", err)
	}
	if err := atomicWrite(p.SkillPath, []byte(p.NewContent), mode); err != nil {
		return nil, fmt.Errorf("write %s: %w", p.SkillPath, err)
	}
	p.LedgerID = entry.ID
	if err := m.setStatus(p, ProposalApplied); err != nil {
		return nil, err
	}
	entry.Root = root
	return &entry, nil
}

// ProposalCounts returns the pending proposals and how many of them were
// created after the user last acknowledged them (MarkSeen).
func (m *ProposalManager) ProposalCounts() (pending, fresh int) {
	list, err := m.List(ProposalPending)
	if err != nil {
		return 0, 0
	}
	seen := m.lastSeen()
	for _, p := range list {
		pending++
		if p.Created.After(seen) {
			fresh++
		}
	}
	return pending, fresh
}

func (m *ProposalManager) seenPath() string {
	root := m.projectRoot()
	if root == "" {
		return ""
	}
	return filepath.Join(root, proposalsDirName, seenFileName)
}

func (m *ProposalManager) lastSeen() time.Time {
	path := m.seenPath()
	if path == "" {
		return time.Time{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw)))
	if err != nil {
		return time.Time{}
	}
	return t
}

// MarkSeen records that the user saw the pending proposals: the next hint
// only counts proposals created after now.
func (m *ProposalManager) MarkSeen() error {
	path := m.seenPath()
	if path == "" {
		return nil
	}
	return atomicWrite(path, []byte(m.clock().Format(time.RFC3339Nano)+"\n"), 0o644)
}

// PendingHint returns the display-only hint shown at the start of a new
// session ("" when nothing new is pending). It is never part of the model
// prompt. Showing it does not mark the proposals as seen.
func (m *ProposalManager) PendingHint() string {
	pending, fresh := m.ProposalCounts()
	if fresh == 0 {
		return ""
	}
	noun := "proposals"
	if pending == 1 {
		noun = "proposal"
	}
	return fmt.Sprintf("%d skill %s pending review (%d new) - /proposals", pending, noun, fresh)
}
