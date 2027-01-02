package skills

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aymanbagabas/go-udiff"
	"gopkg.in/yaml.v3"

	"github.com/digiogithub/pando/internal/safefile"
	"github.com/digiogithub/pando/internal/skills/catalog"
	"github.com/digiogithub/pando/pkg/product"
)

// Reviewable skill patch proposals.
//
// A proposal is a targeted edit to an existing SKILL.md, written as a file
// under <skills root>/proposals/<id>.md (frontmatter + unified diff). Nothing
// reaches the skill until a human applies it, and apply refuses when the skill
// changed since the proposal was made. Every apply is appended to
// <skills root>/.ledger.jsonl and can be rolled back.
//
// The skills root of a proposal is the project's <workDir>/.pando/skills for
// project skills (.pando/skills and .claude/skills) and ~/.pando/skills for
// global ones. ~/.claude/skills, catalog-installed skills, skills with
// `locked: true` and skills outside those roots are never patch targets.

// Proposal statuses.
const (
	ProposalPending    = "pending"
	ProposalApplied    = "applied"
	ProposalRejected   = "rejected"
	ProposalStale      = "stale"
	ProposalRolledBack = "rolled_back"
)

// Proposal origins.
const (
	OriginJudge       = "judge"
	OriginUser        = "user"
	OriginTriggerEval = "trigger-eval"
	// OriginAgent is a proposal filed by the model through the skill_propose tool.
	OriginAgent = "agent"
	// OriginSweeper is a retirement proposed by the evaluator's background sweeper.
	OriginSweeper = "sweeper"
)

// Proposal kinds. An empty kind is a patch (proposals written before kinds existed).
const (
	// KindPatch is an exact old_string/new_string edit of an existing SKILL.md.
	KindPatch = "patch"
	// KindNewSkill creates a new SKILL.md under the project skills directory.
	KindNewSkill = "new_skill"
	// KindRetire retires an approved learned rule (its file becomes rejected).
	KindRetire = "retire"
)

// Ledger actions.
const (
	LedgerApply    = "apply"
	LedgerRollback = "rollback"
)

const (
	proposalsDirName = "proposals"
	ledgerFileName   = ".ledger.jsonl"
	maxPatchBytes    = 8 * 1024
)

var (
	// ErrNotPatchable is wrapped by every ownership refusal.
	ErrNotPatchable = errors.New("skill is not a patch target")
	// ErrStale means the skill changed since the proposal was made.
	ErrStale = errors.New("skill changed since the proposal was made (stale base)")
	// ErrNoMatch means old_string does not occur in the skill.
	ErrNoMatch = errors.New("old_string not found in the skill")
	// ErrAmbiguous means old_string occurs more than once.
	ErrAmbiguous = errors.New("old_string occurs more than once in the skill")
	// ErrNotFound means there is no proposal or ledger entry with that id.
	ErrNotFound = errors.New("not found")
	// ErrRejectedBefore means an identical proposal was rejected earlier.
	ErrRejectedBefore = errors.New("an identical proposal was already rejected")
)

// Proposal is one reviewable patch of a SKILL.md.
type Proposal struct {
	ID string `yaml:"id" json:"id"`
	// Kind is patch (default), new_skill or retire.
	Kind          string    `yaml:"kind,omitempty" json:"kind"`
	Skill         string    `yaml:"skill" json:"skill"`
	SkillPath     string    `yaml:"skill_path" json:"skill_path"`
	BaseSHA256    string    `yaml:"base_sha256" json:"base_sha256"`
	Status        string    `yaml:"status" json:"status"`
	Origin        string    `yaml:"origin" json:"origin"`
	SourceSession string    `yaml:"source_session,omitempty" json:"source_session,omitempty"`
	Model         string    `yaml:"model,omitempty" json:"model,omitempty"`
	Confidence    float64   `yaml:"confidence,omitempty" json:"confidence,omitempty"`
	Created       time.Time `yaml:"created" json:"created"`
	Rationale     string    `yaml:"rationale,omitempty" json:"rationale,omitempty"`
	// OldString/NewString are the exact edit. An empty OldString appends
	// NewString at the end of the skill.
	OldString string `yaml:"old_string" json:"old_string"`
	NewString string `yaml:"new_string" json:"new_string"`
	// NewContent is the complete file written by a new_skill or retire
	// proposal (patches use OldString/NewString).
	NewContent string `yaml:"new_content,omitempty" json:"new_content,omitempty"`
	// LedgerID is set once the proposal was applied.
	LedgerID string `yaml:"ledger_id,omitempty" json:"ledger_id,omitempty"`

	// Diff is the unified diff (the file body); Path is the proposal file.
	Diff string `yaml:"-" json:"diff"`
	Path string `yaml:"-" json:"path"`
}

// PatchRequest asks for a proposal.
type PatchRequest struct {
	Skill         string
	SkillPath     string // path of the SKILL.md
	OldString     string
	NewString     string
	Rationale     string
	Origin        string
	SourceSession string
	Model         string
	Confidence    float64
}

// LedgerEntry records one apply or rollback.
type LedgerEntry struct {
	ID            string `json:"id"`
	Kind          string `json:"kind,omitempty"`
	Timestamp     string `json:"ts"`
	Actor         string `json:"actor"`
	Origin        string `json:"origin,omitempty"`
	Action        string `json:"action"`
	Skill         string `json:"skill"`
	SkillPath     string `json:"skill_path"`
	ProposalID    string `json:"proposal_id,omitempty"`
	SourceSession string `json:"source_session,omitempty"`
	BeforeSHA256  string `json:"before_sha256"`
	AfterSHA256   string `json:"after_sha256"`
	BeforeContent string `json:"before_content"`
	// RollbackOf is the ledger id a rollback entry undoes.
	RollbackOf string `json:"rollback_of,omitempty"`
	// Root is the skills root holding the ledger (not serialised).
	Root string `json:"-"`
}

// ProposalManager reads and writes proposals for a project and the user's
// global skills.
type ProposalManager struct {
	WorkDir string
	Home    string
	// now is overridable in tests.
	now func() time.Time
}

var proposalMu sync.Mutex

// NewProposalManager returns a manager for workDir. An empty home resolves to
// the user's home directory.
func NewProposalManager(workDir, home string) *ProposalManager {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return &ProposalManager{WorkDir: workDir, Home: home, now: time.Now}
}

func (m *ProposalManager) clock() time.Time {
	if m.now != nil {
		return m.now().UTC()
	}
	return time.Now().UTC()
}

func (m *ProposalManager) projectRoot() string {
	if m.WorkDir == "" {
		return ""
	}
	return filepath.Join(m.WorkDir, product.DirName(), "skills")
}

func (m *ProposalManager) globalRoot() string {
	if m.Home == "" {
		return ""
	}
	return filepath.Join(m.Home, product.DirName(), "skills")
}

func (m *ProposalManager) roots() []string {
	var out []string
	for _, r := range []string{m.projectRoot(), m.globalRoot()} {
		if r != "" {
			out = append(out, r)
		}
	}
	return out
}

func realPath(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func within(path, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(realPath(root), realPath(path))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !filepath.IsAbs(rel)
}

// Classify decides whether skillPath may be patched and returns the skills
// root that holds its proposals and ledger.
func (m *ProposalManager) Classify(skillPath string) (string, error) {
	if strings.TrimSpace(skillPath) == "" {
		return "", fmt.Errorf("%w: no path", ErrNotPatchable)
	}
	if filepath.Base(skillPath) != SkillFileName {
		return "", fmt.Errorf("%w: %s is not a %s", ErrNotPatchable, skillPath, SkillFileName)
	}
	if m.Home != "" && within(skillPath, filepath.Join(m.Home, ".claude")) {
		return "", fmt.Errorf("%w: ~/.claude/skills belongs to Claude Code", ErrNotPatchable)
	}
	var (
		root  string
		owner string // directory holding catalog-lock.json
	)
	switch {
	case within(skillPath, m.projectRoot()):
		root, owner = m.projectRoot(), m.projectRoot()
	case m.WorkDir != "" && within(skillPath, filepath.Join(m.WorkDir, ".claude", "skills")):
		root, owner = m.projectRoot(), filepath.Join(m.WorkDir, ".claude", "skills")
	case m.WorkDir != "" && within(skillPath, filepath.Join(m.WorkDir, AgentsSkillsDir)):
		root, owner = m.projectRoot(), filepath.Join(m.WorkDir, AgentsSkillsDir)
	case within(skillPath, m.globalRoot()):
		root, owner = m.globalRoot(), m.globalRoot()
	default:
		return "", fmt.Errorf("%w: %s is outside the project and user skill roots", ErrNotPatchable, skillPath)
	}
	if within(skillPath, filepath.Join(root, "learned")) || within(skillPath, filepath.Join(root, proposalsDirName)) {
		return "", fmt.Errorf("%w: reserved directory", ErrNotPatchable)
	}
	dirName := filepath.Base(filepath.Dir(skillPath))
	if lock, err := catalog.ReadLock(owner); err == nil {
		for key, entry := range lock.Skills {
			if key == dirName || entry.Name == dirName {
				return "", fmt.Errorf("%w: %q was installed from the catalog", ErrNotPatchable, dirName)
			}
		}
	}
	parsed, err := ParseSkillFile(skillPath)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNotPatchable, err)
	}
	if parsed.Metadata.Locked {
		return "", fmt.Errorf("%w: %q is locked", ErrNotPatchable, parsed.Metadata.Name)
	}
	return root, nil
}

// frontmatterEnd returns the byte offset just after the closing frontmatter
// delimiter line, or 0 when the content has no frontmatter.
func frontmatterEnd(content string) int {
	rest := strings.TrimPrefix(content, "\xef\xbb\xbf")
	offset := len(content) - len(rest)
	lines := strings.SplitAfter(rest, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return 0
	}
	pos := len(lines[0])
	for _, l := range lines[1:] {
		pos += len(l)
		if strings.TrimSpace(l) == "---" {
			return offset + pos
		}
	}
	return 0
}

// applyEdit applies the edit to content, requiring old to occur exactly once
// in the body (an empty old appends new at the end).
func applyEdit(content, old, newText string) (string, error) {
	if old == "" {
		out := content
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
		return out + strings.TrimRight(newText, "\n") + "\n", nil
	}
	switch strings.Count(content, old) {
	case 0:
		return "", ErrNoMatch
	case 1:
	default:
		return "", ErrAmbiguous
	}
	idx := strings.Index(content, old)
	if idx < frontmatterEnd(content) {
		return "", fmt.Errorf("%w: the edit touches the frontmatter", ErrNoMatch)
	}
	return content[:idx] + newText + content[idx+len(old):], nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

var slugRe = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	s = strings.Trim(slugRe.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if s == "" {
		return "skill"
	}
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

// Propose validates a patch and writes it as a pending proposal. An identical
// pending proposal is returned instead of a duplicate; one that was rejected
// before is refused with ErrRejectedBefore.
func (m *ProposalManager) Propose(req PatchRequest) (*Proposal, error) {
	if strings.TrimSpace(req.Skill) == "" {
		return nil, errors.New("proposal: skill name is required")
	}
	if strings.TrimSpace(req.NewString) == "" {
		return nil, errors.New("proposal: new_string is empty")
	}
	if req.OldString == req.NewString {
		return nil, errors.New("proposal: old_string and new_string are identical")
	}
	if len(req.NewString) > maxPatchBytes || len(req.OldString) > maxPatchBytes {
		return nil, fmt.Errorf("proposal: edit larger than %d bytes", maxPatchBytes)
	}
	root, err := m.Classify(req.SkillPath)
	if err != nil {
		return nil, err
	}
	if err := checkNoSecrets(req.NewString); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(req.SkillPath)
	if err != nil {
		return nil, fmt.Errorf("proposal: read skill: %w", err)
	}
	content := string(raw)
	updated, err := applyEdit(content, req.OldString, req.NewString)
	if err != nil {
		return nil, fmt.Errorf("proposal: %w", err)
	}
	if err := checkStillParses(req.SkillPath, content, updated); err != nil {
		return nil, fmt.Errorf("proposal: %w", err)
	}

	id := slug(req.Skill) + "-" + sha256Hex([]byte(req.Skill + "\x00" + req.OldString + "\x00" + req.NewString))[:8]
	proposalMu.Lock()
	defer proposalMu.Unlock()
	if existing, err := m.load(filepath.Join(root, proposalsDirName, id+".md")); err == nil {
		switch existing.Status {
		case ProposalPending:
			return existing, nil
		case ProposalRejected:
			return nil, ErrRejectedBefore
		}
	}

	origin := req.Origin
	if origin == "" {
		origin = OriginUser
	}
	p := &Proposal{
		ID: id, Kind: KindPatch, Skill: req.Skill, SkillPath: req.SkillPath, BaseSHA256: sha256Hex(raw),
		Status: ProposalPending, Origin: origin, SourceSession: req.SourceSession,
		Model: req.Model, Confidence: req.Confidence, Created: m.clock(),
		Rationale: strings.TrimSpace(req.Rationale), OldString: req.OldString, NewString: req.NewString,
		Diff: udiff.Unified("a/"+req.Skill+"/"+SkillFileName, "b/"+req.Skill+"/"+SkillFileName, content, updated),
		Path: filepath.Join(root, proposalsDirName, id+".md"),
	}
	if err := writeProposal(p); err != nil {
		return nil, err
	}
	return p, nil
}

// checkStillParses makes sure an edit keeps the skill loadable under the same name.
func checkStillParses(path, before, after string) error {
	dir := filepath.Base(filepath.Dir(path))
	b, err := ParseSkillContent(before, dir)
	if err != nil {
		return err
	}
	a, err := ParseSkillContent(after, dir)
	if err != nil {
		return fmt.Errorf("the edit breaks the skill: %w", err)
	}
	if a.Metadata.Name != b.Metadata.Name {
		return errors.New("the edit changes the skill name")
	}
	return nil
}

func renderProposal(p *Proposal) ([]byte, error) {
	front, err := yaml.Marshal(p)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.WriteString("---\n")
	buf.Write(front)
	buf.WriteString("---\n\n")
	buf.WriteString(p.Diff)
	if !strings.HasSuffix(p.Diff, "\n") {
		buf.WriteString("\n")
	}
	return buf.Bytes(), nil
}

func writeProposal(p *Proposal) error {
	data, err := renderProposal(p)
	if err != nil {
		return err
	}
	return atomicWrite(p.Path, data, 0o644)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func (m *ProposalManager) load(path string) (*Proposal, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	if !strings.HasPrefix(text, "---\n") {
		return nil, fmt.Errorf("proposal %s: missing frontmatter", path)
	}
	rest := text[len("---\n"):]
	end := strings.Index(rest, "\n---\n")
	if end < 0 {
		return nil, fmt.Errorf("proposal %s: unterminated frontmatter", path)
	}
	var p Proposal
	if err := yaml.Unmarshal([]byte(rest[:end+1]), &p); err != nil {
		return nil, fmt.Errorf("proposal %s: %w", path, err)
	}
	p.Diff = strings.TrimLeft(rest[end+len("\n---\n"):], "\n")
	p.Path = path
	if p.Kind == "" {
		p.Kind = KindPatch
	}
	return &p, nil
}

// List returns the proposals of the project and the global store, newest
// first, optionally filtered by status (empty = all).
func (m *ProposalManager) List(status string) ([]Proposal, error) {
	var out []Proposal
	for _, root := range m.roots() {
		entries, err := os.ReadDir(filepath.Join(root, proposalsDirName))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
				continue
			}
			p, err := m.load(filepath.Join(root, proposalsDirName, e.Name()))
			if err != nil {
				continue
			}
			if status == "" || p.Status == status {
				out = append(out, *p)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	return out, nil
}

// Get returns the proposal with the given id.
func (m *ProposalManager) Get(id string) (*Proposal, error) {
	if id == "" || strings.ContainsAny(id, `/\`) || strings.Contains(id, "..") {
		return nil, fmt.Errorf("proposal %q: %w", id, ErrNotFound)
	}
	for _, root := range m.roots() {
		p, err := m.load(filepath.Join(root, proposalsDirName, id+".md"))
		if err == nil {
			return p, nil
		}
	}
	return nil, fmt.Errorf("proposal %q: %w", id, ErrNotFound)
}

// Diff returns the unified diff of a proposal.
func (m *ProposalManager) Diff(id string) (string, error) {
	p, err := m.Get(id)
	if err != nil {
		return "", err
	}
	return p.Diff, nil
}

func (m *ProposalManager) setStatus(p *Proposal, status string) error {
	p.Status = status
	return writeProposal(p)
}

// Reject marks a pending proposal as rejected; it is never proposed again.
func (m *ProposalManager) Reject(id string) error {
	proposalMu.Lock()
	defer proposalMu.Unlock()
	p, err := m.Get(id)
	if err != nil {
		return err
	}
	if p.Status != ProposalPending && p.Status != ProposalStale {
		return fmt.Errorf("proposal %s is %s, only pending or stale proposals can be rejected", id, p.Status)
	}
	return m.setStatus(p, ProposalRejected)
}

// Apply writes a pending proposal into its skill. It refuses (and marks the
// proposal stale) when the skill changed since the proposal was made, and when
// the skill is no longer a patch target.
func (m *ProposalManager) Apply(id, actor string) (*LedgerEntry, error) {
	proposalMu.Lock()
	defer proposalMu.Unlock()
	p, err := m.Get(id)
	if err != nil {
		return nil, err
	}
	if p.Status != ProposalPending {
		return nil, fmt.Errorf("proposal %s is %s, only pending proposals can be applied", id, p.Status)
	}
	if p.Kind == KindNewSkill || p.Kind == KindRetire {
		return m.applyContentLocked(p, actor)
	}
	root, err := m.Classify(p.SkillPath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p.SkillPath)
	if err != nil {
		return nil, fmt.Errorf("read skill: %w", err)
	}
	if sha256Hex(raw) != p.BaseSHA256 {
		_ = m.setStatus(p, ProposalStale)
		return nil, ErrStale
	}
	updated, err := applyEdit(string(raw), p.OldString, p.NewString)
	if err != nil {
		return nil, err
	}
	if err := checkStillParses(p.SkillPath, string(raw), updated); err != nil {
		return nil, err
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(p.SkillPath); err == nil {
		mode = info.Mode().Perm()
	}
	entry := LedgerEntry{
		ID: newLedgerID(m.clock()), Timestamp: m.clock().Format(time.RFC3339), Actor: orDefault(actor, "user"),
		Origin: p.Origin, Action: LedgerApply, Skill: p.Skill, SkillPath: p.SkillPath, ProposalID: p.ID,
		SourceSession: p.SourceSession, BeforeSHA256: sha256Hex(raw), AfterSHA256: sha256Hex([]byte(updated)),
		BeforeContent: string(raw),
	}
	// Ledger first: an entry without a changed file is harmless (rollback
	// refuses on the unchanged hash), a changed file without an entry is not.
	if err := appendLedger(root, entry); err != nil {
		return nil, fmt.Errorf("write ledger: %w", err)
	}
	if err := atomicWrite(p.SkillPath, []byte(updated), mode); err != nil {
		return nil, fmt.Errorf("write skill: %w", err)
	}
	p.LedgerID = entry.ID
	if err := m.setStatus(p, ProposalApplied); err != nil {
		return nil, err
	}
	entry.Root = root
	return &entry, nil
}

// Ledger returns the entries of the project and global ledgers, oldest first.
func (m *ProposalManager) Ledger() ([]LedgerEntry, error) {
	var out []LedgerEntry
	for _, root := range m.roots() {
		entries, err := readLedger(root)
		if err != nil {
			return nil, err
		}
		out = append(out, entries...)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Timestamp < out[j].Timestamp })
	return out, nil
}

// Rollback restores the skill to its content before the given apply entry. It
// refuses when the skill changed again after that apply.
func (m *ProposalManager) Rollback(entryID, actor string) (*LedgerEntry, error) {
	proposalMu.Lock()
	defer proposalMu.Unlock()
	all, err := m.Ledger()
	if err != nil {
		return nil, err
	}
	var target *LedgerEntry
	for i := range all {
		if all[i].ID == entryID {
			target = &all[i]
		}
	}
	if target == nil {
		return nil, fmt.Errorf("ledger entry %q: %w", entryID, ErrNotFound)
	}
	if target.Action != LedgerApply {
		return nil, fmt.Errorf("ledger entry %s is a %s, only applies can be rolled back", entryID, target.Action)
	}
	for _, e := range all {
		if e.RollbackOf == entryID {
			return nil, fmt.Errorf("ledger entry %s was already rolled back by %s", entryID, e.ID)
		}
	}
	root, err := m.rootFor(target.Kind, target.SkillPath)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(target.SkillPath)
	if err != nil {
		return nil, fmt.Errorf("read skill: %w", err)
	}
	if sha256Hex(raw) != target.AfterSHA256 {
		return nil, errors.New("skill changed after this apply; refusing to roll back over later edits")
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(target.SkillPath); err == nil {
		mode = info.Mode().Perm()
	}
	entry := LedgerEntry{
		ID: newLedgerID(m.clock()), Kind: target.Kind, Timestamp: m.clock().Format(time.RFC3339), Actor: orDefault(actor, "user"),
		Origin: target.Origin, Action: LedgerRollback, Skill: target.Skill, SkillPath: target.SkillPath,
		ProposalID: target.ProposalID, SourceSession: target.SourceSession,
		BeforeSHA256: target.AfterSHA256, AfterSHA256: target.BeforeSHA256,
		BeforeContent: string(raw), RollbackOf: target.ID,
	}
	if err := appendLedger(root, entry); err != nil {
		return nil, fmt.Errorf("write ledger: %w", err)
	}
	if target.BeforeSHA256 == "" {
		// The apply created the file (new_skill): rolling back removes it.
		if err := os.Remove(target.SkillPath); err != nil {
			return nil, fmt.Errorf("remove skill: %w", err)
		}
		_ = os.Remove(filepath.Dir(target.SkillPath)) // only succeeds when empty
	} else if err := atomicWrite(target.SkillPath, []byte(target.BeforeContent), mode); err != nil {
		return nil, fmt.Errorf("write skill: %w", err)
	}
	if p, err := m.Get(target.ProposalID); err == nil && p.Status == ProposalApplied {
		_ = m.setStatus(p, ProposalRolledBack)
	}
	entry.Root = root
	return &entry, nil
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func newLedgerID(t time.Time) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	return t.Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:])
}

func ledgerPath(root string) string { return filepath.Join(root, ledgerFileName) }

func appendLedger(root string, e LedgerEntry) error {
	line, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	f, err := safefile.OpenFile(ledgerPath(root), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(line, '\n')); err != nil {
		return err
	}
	return f.Sync()
}

func readLedger(root string) ([]LedgerEntry, error) {
	raw, err := os.ReadFile(ledgerPath(root))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []LedgerEntry
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var e LedgerEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		e.Root = root
		out = append(out, e)
	}
	return out, nil
}
