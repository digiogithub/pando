package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type SkillManager struct {
	skills       map[string]*Skill
	loadOrder    []string
	maxCacheSize int
	mu           sync.RWMutex

	discoveryPaths []string
	lastScan       time.Time
}

// rescanInterval throttles the directory re-scan done by RefreshIfChanged.
const rescanInterval = 5 * time.Second

func NewSkillManager(maxCache int) *SkillManager {
	return &SkillManager{
		skills:       make(map[string]*Skill),
		maxCacheSize: maxCache,
	}
}

func (m *SkillManager) LoadAll(paths []string) error {
	loaded := make(map[string]*Skill, len(paths))
	for _, path := range paths {
		skillPath, err := resolveSkillPath(path)
		if err != nil {
			return err
		}

		skill, err := ParseSkillFile(skillPath)
		if err != nil {
			return err
		}

		if _, exists := loaded[skill.Metadata.Name]; exists {
			return fmt.Errorf("duplicate skill name %q", skill.Metadata.Name)
		}

		skill.Instructions = ""
		skill.Resources = nil
		skill.LoadedLevel = LevelMetadata
		skill.ModTime, skill.Size = statSkill(skill.SourcePath)
		loaded[skill.Metadata.Name] = skill
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	for name := range loaded {
		if _, exists := m.skills[name]; exists {
			return fmt.Errorf("duplicate skill name %q", name)
		}
	}

	for name, skill := range loaded {
		m.skills[name] = skill
	}

	return nil
}

func (m *SkillManager) GetAllMetadata() []SkillMetadata {
	// Cheap per-call freshness check: a stat per known SKILL.md plus a
	// throttled re-scan. The system prompt is built once per session, so new
	// or changed skills show up in new sessions.
	m.RefreshIfChanged()

	m.mu.RLock()
	defer m.mu.RUnlock()

	metadata := make([]SkillMetadata, 0, len(m.skills))
	for _, skill := range m.skills {
		metadata = append(metadata, skill.Metadata)
	}

	sort.Slice(metadata, func(i, j int) bool {
		return metadata[i].Name < metadata[j].Name
	})

	return metadata
}

// Exists reports whether a skill with this name was discovered.
func (m *SkillManager) Exists(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.skills[name]
	return ok
}

// ModelInvocable reports whether the model may load the named skill on its
// own: it exists and is not marked disable-model-invocation.
func (m *SkillManager) ModelInvocable(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	skill, ok := m.skills[name]
	return ok && !skill.Metadata.DisableModelInvocation
}

// ModelInvocableNames returns the sorted names of the skills the model may load.
func (m *SkillManager) ModelInvocableNames() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.skills))
	for name, skill := range m.skills {
		if !skill.Metadata.DisableModelInvocation {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// SourcePath returns the SKILL.md path of a discovered skill ("" if unknown).
func (m *SkillManager) SourcePath(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if skill, ok := m.skills[name]; ok {
		return skill.SourcePath
	}
	return ""
}

func (m *SkillManager) IsLoaded(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	skill, ok := m.skills[name]
	if !ok {
		return false
	}

	return skill.LoadedLevel >= LevelInstructions && strings.TrimSpace(skill.Instructions) != ""
}

func (m *SkillManager) SetLoaded(name string, loaded bool) error {
	if loaded {
		_, err := m.GetInstructions(name)
		return err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	skill, ok := m.skills[name]
	if !ok {
		return fmt.Errorf("skill %q not found", name)
	}

	skill.Instructions = ""
	skill.Resources = nil
	skill.LoadedLevel = LevelMetadata

	for i, existing := range m.loadOrder {
		if existing == name {
			m.loadOrder = append(m.loadOrder[:i], m.loadOrder[i+1:]...)
			break
		}
	}

	return nil
}

func (m *SkillManager) GetInstructions(name string) (string, error) {
	m.mu.Lock()
	skill, ok := m.skills[name]
	if !ok {
		m.mu.Unlock()
		return "", fmt.Errorf("skill %q not found", name)
	}
	if skill.LoadedLevel >= LevelInstructions && skill.Instructions != "" && !skillFileChanged(skill) {
		skill.LastAccessed = time.Now()
		m.touchLRULocked(name)
		instructions := skill.Instructions
		m.mu.Unlock()
		return instructions, nil
	}
	sourcePath := skill.SourcePath
	m.mu.Unlock()

	parsed, err := ParseSkillFile(sourcePath)
	if err != nil {
		return "", err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	skill, ok = m.skills[name]
	if !ok {
		return "", fmt.Errorf("skill %q not found", name)
	}

	skill.Metadata = parsed.Metadata
	skill.Instructions = parsed.Instructions
	skill.Resources = nil
	skill.ModTime, skill.Size = statSkill(sourcePath)
	if skill.LoadedLevel < LevelInstructions {
		skill.LoadedLevel = LevelInstructions
	}
	skill.LastAccessed = time.Now()
	m.touchLRULocked(name)
	m.enforceCacheLimitLocked()

	return skill.Instructions, nil
}

func (m *SkillManager) GetResource(name, resourcePath string) ([]byte, error) {
	if _, err := m.GetInstructions(name); err != nil {
		return nil, err
	}

	m.mu.Lock()
	skill, ok := m.skills[name]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("skill %q not found", name)
	}

	cleanResourcePath := filepath.Clean(resourcePath)
	for _, resource := range skill.Resources {
		if resource.Path == cleanResourcePath {
			skill.LastAccessed = time.Now()
			content := append([]byte(nil), resource.Content...)
			m.mu.Unlock()
			return content, nil
		}
	}
	sourcePath := skill.SourcePath
	m.mu.Unlock()

	fullPath, normalizedPath, err := resolveResourceLocation(sourcePath, resourcePath)
	if err != nil {
		return nil, err
	}

	content, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("read resource %q for skill %q: %w", resourcePath, name, err)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	skill, ok = m.skills[name]
	if !ok {
		return nil, fmt.Errorf("skill %q not found", name)
	}

	for _, resource := range skill.Resources {
		if resource.Path == normalizedPath {
			return append([]byte(nil), resource.Content...), nil
		}
	}

	skill.Resources = append(skill.Resources, SkillResource{Path: normalizedPath, Content: append([]byte(nil), content...)})
	skill.LoadedLevel = LevelResources
	skill.LastAccessed = time.Now()

	return append([]byte(nil), content...), nil
}

func (m *SkillManager) EvictLRU() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.evictLRULocked()
}

func (m *SkillManager) Recall(name string) error {
	_, err := m.GetInstructions(name)
	return err
}

func (m *SkillManager) EstimateTokens(text string) int {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return 0
	}
	return (len(trimmed) + 3) / 4
}

func (m *SkillManager) enforceCacheLimitLocked() {
	if m.maxCacheSize <= 0 {
		return
	}
	for m.loadedInstructionCountLocked() > m.maxCacheSize {
		m.evictLRULocked()
	}
}

func (m *SkillManager) loadedInstructionCountLocked() int {
	count := 0
	for _, skill := range m.skills {
		if skill.LoadedLevel >= LevelInstructions && skill.Instructions != "" {
			count++
		}
	}
	return count
}

func (m *SkillManager) evictLRULocked() {
	for len(m.loadOrder) > 0 {
		name := m.loadOrder[0]
		m.loadOrder = m.loadOrder[1:]
		skill, ok := m.skills[name]
		if !ok || skill.Instructions == "" {
			continue
		}

		skill.Instructions = ""
		skill.Resources = nil
		skill.LoadedLevel = LevelMetadata
		return
	}
}

func (m *SkillManager) touchLRULocked(name string) {
	for i, existing := range m.loadOrder {
		if existing == name {
			m.loadOrder = append(m.loadOrder[:i], m.loadOrder[i+1:]...)
			break
		}
	}
	m.loadOrder = append(m.loadOrder, name)
}

func resolveSkillPath(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("stat skill path %q: %w", path, err)
	}
	if info.IsDir() {
		path = filepath.Join(path, SkillFileName)
	}
	return filepath.Clean(path), nil
}

func resolveResourceLocation(skillPath, resourcePath string) (string, string, error) {
	if strings.TrimSpace(resourcePath) == "" {
		return "", "", fmt.Errorf("resource path cannot be empty")
	}

	skillDir := filepath.Dir(skillPath)
	cleanPath := filepath.Clean(resourcePath)
	if filepath.IsAbs(cleanPath) {
		return "", "", fmt.Errorf("resource path %q must be relative", resourcePath)
	}

	fullPath := filepath.Join(skillDir, cleanPath)
	relPath, err := filepath.Rel(skillDir, fullPath)
	if err != nil {
		return "", "", fmt.Errorf("resolve resource path %q: %w", resourcePath, err)
	}
	if relPath == ".." || strings.HasPrefix(relPath, ".."+string(os.PathSeparator)) {
		return "", "", fmt.Errorf("resource path %q escapes skill directory", resourcePath)
	}

	return fullPath, relPath, nil
}

func statSkill(path string) (time.Time, int64) {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}, 0
	}
	return info.ModTime(), info.Size()
}

// skillFileChanged reports whether SKILL.md differs from what was parsed.
func skillFileChanged(s *Skill) bool {
	mt, size := statSkill(s.SourcePath)
	return !mt.Equal(s.ModTime) || size != s.Size
}

// SetDiscoveryPaths records the search paths RefreshIfChanged re-scans to pick
// up skills created after startup.
func (m *SkillManager) SetDiscoveryPaths(paths []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.discoveryPaths = append([]string(nil), paths...)
}

// RefreshIfChanged re-reads skills whose SKILL.md changed on disk, drops the
// ones that disappeared and, at most every few seconds, scans the discovery
// paths for new skills. It reports whether anything changed.
func (m *SkillManager) RefreshIfChanged() bool {
	return m.refresh(false)
}

// Reload forces a full refresh, ignoring the re-scan throttle. Call it after
// applying or rolling back a skill patch in the same process.
func (m *SkillManager) Reload() bool {
	return m.refresh(true)
}

func (m *SkillManager) refresh(force bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	changed := false
	for name, skill := range m.skills {
		if _, err := os.Stat(skill.SourcePath); err != nil {
			delete(m.skills, name)
			m.dropLoadOrderLocked(name)
			changed = true
			continue
		}
		if !skillFileChanged(skill) {
			continue
		}
		parsed, err := ParseSkillFile(skill.SourcePath)
		if err != nil {
			continue // keep the last good version
		}
		m.adoptLocked(skill, parsed)
		changed = true
	}

	if len(m.discoveryPaths) > 0 && (force || time.Since(m.lastScan) >= rescanInterval) {
		m.lastScan = time.Now()
		if found, err := DiscoverSkills(m.discoveryPaths); err == nil {
			for _, d := range found {
				name := d.Metadata.Name
				existing, ok := m.skills[name]
				switch {
				case !ok:
					m.skills[name] = m.newMetadataSkill(d)
					changed = true
				case existing.SourcePath != d.SourcePath:
					m.adoptLocked(existing, d)
					changed = true
				}
			}
		}
	}
	return changed
}

func (m *SkillManager) newMetadataSkill(d *Skill) *Skill {
	s := &Skill{}
	m.adoptLocked(s, d)
	return s
}

// adoptLocked replaces s with the freshly parsed skill, as metadata only.
func (m *SkillManager) adoptLocked(s *Skill, parsed *Skill) {
	s.Metadata = parsed.Metadata
	s.SourcePath = parsed.SourcePath
	s.Instructions = ""
	s.Resources = nil
	s.LoadedLevel = LevelMetadata
	s.ModTime, s.Size = statSkill(parsed.SourcePath)
	m.dropLoadOrderLocked(parsed.Metadata.Name)
}

func (m *SkillManager) dropLoadOrderLocked(name string) {
	for i, existing := range m.loadOrder {
		if existing == name {
			m.loadOrder = append(m.loadOrder[:i], m.loadOrder[i+1:]...)
			return
		}
	}
}

// BaseDir returns the directory holding the skill's SKILL.md ("" if unknown).
func (m *SkillManager) BaseDir(name string) string {
	if p := m.SourcePath(name); p != "" {
		return filepath.Dir(p)
	}
	return ""
}

// ListResources lists the skill's bundled files (relative, slash-separated,
// sorted, SKILL.md and hidden entries excluded). At most max are returned; the
// second value is how many more exist.
func (m *SkillManager) ListResources(name string, max int) ([]string, int) {
	dir := m.BaseDir(name)
	if dir == "" {
		return nil, 0
	}
	var all []string
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		base := d.Name()
		if path != dir && (strings.HasPrefix(base, ".") || base == "node_modules" || base == "__pycache__") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() || (base == SkillFileName && filepath.Dir(path) == dir) {
			return nil
		}
		if rel, err := filepath.Rel(dir, path); err == nil {
			all = append(all, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(all)
	if max > 0 && len(all) > max {
		return all[:max], len(all) - max
	}
	return all, 0
}
