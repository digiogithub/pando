package prompt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/luaengine"
	"github.com/digiogithub/pando/internal/skills"
)

// globalEvaluator is the package-level evaluator used for UCB template selection
// and skill injection in BuildPrompt.
var globalEvaluator PromptEvaluator

// SetGlobalEvaluator sets the evaluator used by BuildPrompt for template selection
// and skill injection. Pass nil to disable.
func SetGlobalEvaluator(e PromptEvaluator) {
	globalEvaluator = e
}

func GetAgentPrompt(agentName config.AgentName, provider models.ModelProvider, luaMgr *luaengine.FilterManager) string {
	basePrompt := ""
	switch agentName {
	case config.AgentCoder:
		basePrompt = CoderPrompt(provider)
	case config.AgentTitle:
		basePrompt = TitlePrompt(provider)
	case config.AgentTask:
		basePrompt = TaskPrompt(provider)
	case config.AgentSummarizer:
		basePrompt = SummarizerPrompt(provider)
	case config.AgentContextEnricher:
		basePrompt = ContextEnricherAgentPrompt(provider)
	default:
		basePrompt = "You are a helpful assistant"
	}

	finalPrompt := basePrompt
	if agentName == config.AgentCoder || agentName == config.AgentTask {
		// Add context from project-specific instruction files if they exist
		contextContent := getContextFromPaths()
		logging.Debug("Context content", "Context", contextContent)
		if contextContent != "" {
			finalPrompt = fmt.Sprintf("%s\n\n# Project-Specific Context\n Make sure to follow the instructions in the context below\n%s", basePrompt, contextContent)
		}
	}

	if luaMgr != nil && luaMgr.IsEnabled() {
		hookData := map[string]interface{}{
			"system_prompt": finalPrompt,
			"agent_name":    string(agentName),
			"provider":      string(provider),
		}
		result, err := luaMgr.ExecuteHook(context.Background(), luaengine.HookSystemPrompt, hookData)
		if err == nil && result != nil && result.Modified {
			if modified, ok := result.Data["system_prompt"].(string); ok && modified != "" {
				finalPrompt = modified
			}
		}
	}

	return finalPrompt
}

func FormatMCPToolsForPrompt(toolNames []string) string {
	if len(toolNames) == 0 {
		return ""
	}
	var builder strings.Builder
	builder.WriteString("# MCP Tools Catalog\n")
	for _, name := range toolNames {
		trimmed := strings.TrimSpace(name)
		if trimmed == "" {
			continue
		}
		builder.WriteString("- ")
		builder.WriteString(trimmed)
		builder.WriteByte('\n')
	}
	return strings.TrimRight(builder.String(), "\n")
}

const (
	// skillEntryMaxChars caps one listed skill's description (+ when-to-use).
	skillEntryMaxChars = 250
	// skillWhenToUseMaxChars is the share of an entry reserved for when-to-use,
	// which routes better than the description.
	skillWhenToUseMaxChars = 150
	// skillListingBudget caps the whole listing; the system prompt is frozen
	// per session so this is paid on every turn.
	skillListingBudget = 8 * 1024
)

// truncateRunes shortens text to at most max runes, ending in an ellipsis.
func truncateRunes(text string, max int) string {
	r := []rune(text)
	if len(r) <= max {
		return text
	}
	if max <= 1 {
		return string(r[:max])
	}
	return strings.TrimSpace(string(r[:max-1])) + "…"
}

// InjectSkillsMetadata renders the skills listing. Output is deterministic
// (sorted by name) and bounded: entries are truncated and, once the budget is
// spent, remaining skills are listed by name only.
func InjectSkillsMetadata(availableSkills []skills.SkillMetadata) string {
	if len(availableSkills) == 0 {
		return ""
	}

	sorted := make([]skills.SkillMetadata, len(availableSkills))
	copy(sorted, availableSkills)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	const footer = "\n\nLoad a skill's full instructions with the `skill` tool before doing a task its description covers."
	var (
		builder   strings.Builder
		lineCount int
		overflow  []string
	)

	builder.WriteString("## Available Skills\n")
	for _, skill := range sorted {
		if skill.DisableModelInvocation {
			continue
		}
		name := compactPromptText(skill.Name)
		if name == "" {
			continue
		}

		line := "- **" + name + "**"
		description := compactPromptText(skill.Description)
		whenToUse := compactPromptText(skill.WhenToUse)
		if whenToUse != "" {
			whenToUse = truncateRunes(whenToUse, skillWhenToUseMaxChars)
			remaining := skillEntryMaxChars - len([]rune(whenToUse)) - len(" (use when: )")
			if remaining < 40 {
				remaining = 40
			}
			description = truncateRunes(description, remaining)
		} else {
			description = truncateRunes(description, skillEntryMaxChars)
		}
		if description != "" {
			line += ": " + description
		}
		if whenToUse != "" {
			line += " (use when: " + whenToUse + ")"
		}
		line += "\n"

		if len(overflow) > 0 || builder.Len()+len(line) > skillListingBudget {
			overflow = append(overflow, name)
			continue
		}
		builder.WriteString(line)
		lineCount++
	}

	if lineCount == 0 && len(overflow) == 0 {
		return ""
	}
	if len(overflow) > 0 {
		builder.WriteString("\nMore skills (names only; load any by name with the `skill` tool to read its description and instructions): ")
		builder.WriteString(strings.Join(overflow, ", "))
		builder.WriteByte('\n')
	}

	return strings.TrimRight(builder.String(), "\n") + footer
}

func InjectSkillInstructions(name string, instructions string) string {
	body := strings.TrimSpace(instructions)
	if body == "" {
		return ""
	}

	skillName := compactPromptText(name)
	if skillName == "" {
		return fmt.Sprintf("## Active Skill Instructions\n%s", body)
	}

	return fmt.Sprintf("## Active Skill: %s\n%s", skillName, body)
}

func getContextFromPaths() string {
	return formatContextFiles(LoadContextFilesFromConfig())
}

// LoadContextFilesFromConfig loads project context files using the active config.
func LoadContextFilesFromConfig() []ContextFile {
	cfg := config.Get()
	if cfg == nil {
		return nil
	}

	return LoadContextFiles(cfg.WorkingDir, cfg.ContextPaths)
}

// LoadContextFiles resolves configured project context files in deterministic order.
func LoadContextFiles(workDir string, paths []string) []ContextFile {
	paths = config.EffectiveContextPaths(workDir, paths)
	selectedProjectContextPath, hasSelectedProjectContextPath := config.DetectPreferredProjectContextPath(workDir)

	// Track processed files to avoid duplicates
	processedFiles := make(map[string]bool)
	var processedMutex sync.Mutex
	results := make([]ContextFile, 0)

	for _, path := range paths {
		if hasSelectedProjectContextPath && config.IsPrioritizedProjectContextPath(path) && filepath.Base(path) != selectedProjectContextPath {
			continue
		}

		if strings.HasSuffix(path, "/") {
			_ = filepath.WalkDir(filepath.Join(workDir, path), func(path string, d os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					return nil
				}

				processedMutex.Lock()
				lowerPath := strings.ToLower(path)
				if !processedFiles[lowerPath] {
					processedFiles[lowerPath] = true
					processedMutex.Unlock()

					result, ok := loadContextFile(workDir, path)
					if ok {
						results = append(results, result)
					}
				} else {
					processedMutex.Unlock()
				}
				return nil
			})
			continue
		}

		fullPath := filepath.Join(workDir, path)

		processedMutex.Lock()
		lowerPath := strings.ToLower(fullPath)
		if !processedFiles[lowerPath] {
			processedFiles[lowerPath] = true
			processedMutex.Unlock()

			result, ok := loadContextFile(workDir, fullPath)
			if ok {
				results = append(results, result)
			}
		} else {
			processedMutex.Unlock()
		}
	}

	return results
}

func processContextPaths(workDir string, paths []string) string {
	return formatContextFiles(LoadContextFiles(workDir, paths))
}

func formatContextFiles(files []ContextFile) string {
	results := make([]string, 0, len(files))
	for _, file := range files {
		results = append(results, "# From:"+file.Path+"\n"+file.Content)
	}
	return strings.Join(results, "\n")
}

func loadContextFile(workDir string, filePath string) (ContextFile, bool) {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return ContextFile{}, false
	}

	displayPath := filePath
	if workDir != "" {
		if rel, err := filepath.Rel(workDir, filePath); err == nil && rel != "." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
			displayPath = rel
		}
	}

	return ContextFile{
		Path:    filepath.ToSlash(displayPath),
		Content: string(content),
	}, true
}

func compactPromptText(text string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
}

// BuildOption is a functional option for configuring BuildPrompt.
type BuildOption func(*buildOptions)

type buildOptions struct {
	mcpServers       []string
	tools            []string
	workingDir       string
	isGitRepo        bool
	platform         string
	date             string
	gitBranch        string
	gitStatus        string
	gitRecentCommits string
	projectListing   string
	skillsMetadata   string
	activeSkills     []string
	lspInfo          string
	mcpInstructions  string
	version          string
	model            string
	contextFiles     []ContextFile
	userRequest      string
	// compact forces the compact profile on/off; nil resolves it from the
	// configuration and the model (see compact.go).
	compact *bool
}

// WithMCPServers sets the list of MCP server names for capability detection.
func WithMCPServers(servers []string) BuildOption {
	return func(o *buildOptions) {
		o.mcpServers = servers
	}
}

// WithTools sets the list of available tool names for capability detection.
func WithTools(tools []string) BuildOption {
	return func(o *buildOptions) {
		o.tools = tools
	}
}

// WithEnvironment sets environment information for the prompt.
func WithEnvironment(workingDir string, isGitRepo bool, platform, date string) BuildOption {
	return func(o *buildOptions) {
		o.workingDir = workingDir
		o.isGitRepo = isGitRepo
		o.platform = platform
		o.date = date
	}
}

// WithGitInfo sets git-related information for the prompt.
func WithGitInfo(branch, status, recentCommits string) BuildOption {
	return func(o *buildOptions) {
		o.gitBranch = branch
		o.gitStatus = status
		o.gitRecentCommits = recentCommits
	}
}

// WithProjectListing sets the project directory listing for the prompt.
func WithProjectListing(listing string) BuildOption {
	return func(o *buildOptions) {
		o.projectListing = listing
	}
}

// WithSkills sets skills metadata and active skills for the prompt.
func WithSkills(metadata string, activeSkills []string) BuildOption {
	return func(o *buildOptions) {
		o.skillsMetadata = metadata
		o.activeSkills = activeSkills
	}
}

// WithLSPInfo sets LSP information for the prompt.
func WithLSPInfo(info string) BuildOption {
	return func(o *buildOptions) {
		o.lspInfo = info
	}
}

// WithMCPInstructions sets MCP instructions for the prompt.
func WithMCPInstructions(instructions string) BuildOption {
	return func(o *buildOptions) {
		o.mcpInstructions = instructions
	}
}

// WithVersion sets the application version for the prompt.
func WithVersion(version string) BuildOption {
	return func(o *buildOptions) {
		o.version = version
	}
}

// WithModel sets the model name for the prompt.
func WithModel(model string) BuildOption {
	return func(o *buildOptions) {
		o.model = model
	}
}

// WithContextFiles sets additional context files for the prompt.
func WithContextFiles(files []ContextFile) BuildOption {
	return func(o *buildOptions) {
		o.contextFiles = files
	}
}

// WithUserRequest sets the user's first message for task-type-aware skill injection.
func WithUserRequest(request string) BuildOption {
	return func(o *buildOptions) {
		o.userRequest = request
	}
}

// BuildPrompt constructs a system prompt using the template-based builder.
// This is the new entry point that uses the template infrastructure while
// keeping GetAgentPrompt available for backward compatibility.
func BuildPrompt(ctx context.Context, agentName config.AgentName, provider models.ModelProvider, luaMgr *luaengine.FilterManager, opts ...BuildOption) (string, error) {
	var o buildOptions
	for _, opt := range opts {
		opt(&o)
	}

	cfg := config.Get()

	// Compact profile (small/local models): the prompt describes only the
	// core tools the provider wrapper will send.
	compact := resolveCompactProfile(agentName, provider, o.model, o.compact)
	if compact {
		o.tools = compactToolNames(o.tools)
	}

	// Detect capabilities
	detector := NewCapabilityDetector(cfg, o.mcpServers, o.tools)
	caps := detector.Detect()
	brave, perplexity, exa := detector.DetectWebSearchDetails()

	toolSet := make(map[string]bool, len(o.tools))
	for _, t := range o.tools {
		toolSet[strings.ToLower(strings.TrimSpace(t))] = true
	}

	hasSkills := o.skillsMetadata != "" || len(o.activeSkills) > 0

	data := &PromptData{
		AgentName:         string(agentName),
		Version:           o.version,
		WorkingDir:        o.workingDir,
		IsGitRepo:         o.isGitRepo,
		Platform:          o.platform,
		Date:              o.date,
		GitBranch:         o.gitBranch,
		GitStatus:         o.gitStatus,
		GitRecentCommits:  o.gitRecentCommits,
		ProjectListing:    o.projectListing,
		Provider:          string(provider),
		Model:             o.model,
		ModelFamily:       ClassifyModelFamily(string(provider), o.model),
		Tools:             o.tools,
		HasBash:           toolSet["bash"],
		HasEdit:           toolSet["edit"],
		HasPatch:          toolSet["patch"] || toolSet["apply_patch"],
		HasToolSearch:     toolSet["tool_search"],
		HasCacheRead:      toolSet["cache_read"],
		HasSessionHistory: toolSet["session_history"],
		HasRemembrances:   caps["remembrances"],
		HasOrchestration:  caps["orchestration"],
		HasWebSearch:      caps["web_search"],
		HasCodeIndexing:   caps["code_indexing"],
		HasLSP:            caps["lsp"],
		HasSkills:         hasSkills,
		HasBraveSearch:    brave,
		HasPerplexity:     perplexity,
		HasExaSearch:      exa,
		ContextFiles:      o.contextFiles,
		SkillsMetadata:    o.skillsMetadata,
		ActiveSkills:      o.activeSkills,
		LSPInfo:           o.lspInfo,
		MCPInstructions:   o.mcpInstructions,
		Config:            cfg,
		UserRequest:       o.userRequest,
		Compact:           compact,
	}

	builder := NewPromptBuilder(string(agentName), string(provider), data, luaMgr)
	if globalEvaluator != nil {
		builder.SetEvaluator(globalEvaluator)
	}
	return builder.Build(ctx)
}
