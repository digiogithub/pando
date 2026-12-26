package prompt

import "github.com/digiogithub/pando/internal/config"

// PromptData contains all data available for template rendering.
type PromptData struct {
	// Identity
	AgentName string
	AgentRole string
	Version   string

	// Environment
	WorkingDir       string
	IsGitRepo        bool
	Platform         string
	Date             string
	GitBranch        string
	GitStatus        string
	GitRecentCommits string
	ProjectListing   string

	// Provider
	Provider    string
	Model       string
	ModelFamily ModelFamily // Classified model family for template selection

	// Tools holds the names of the tools available to the agent. The
	// Has* tool flags below drive tool-conditional guidance.
	Tools         []string
	HasBash       bool
	HasEdit       bool
	HasPatch      bool
	HasToolSearch bool
	HasCacheRead  bool
	// HasSessionHistory is true when the session_history tool is available.
	HasSessionHistory bool

	// Capabilities (conditional section flags)
	HasRemembrances  bool
	HasOrchestration bool // mesnada sub-agents
	HasWebSearch     bool
	HasCodeIndexing  bool
	HasLSP           bool
	HasSkills        bool

	// Web search detail flags (for template conditionals)
	HasBraveSearch bool
	HasPerplexity  bool
	HasExaSearch   bool

	// Context
	ContextFiles    []ContextFile
	SkillsMetadata  string
	ActiveSkills    []string
	LSPInfo         string
	MCPInstructions string

	// Task context (optional; used for task-type-aware skill injection)
	UserRequest string

	// Compact selects the compact-profile prompt (small/local models).
	Compact bool

	// Config reference
	Config *config.Config
}

// ContextFile represents a loaded project context file.
type ContextFile struct {
	Path    string
	Content string
}

// PromptSection represents a rendered template section.
type PromptSection struct {
	Name    string
	Content string
}
