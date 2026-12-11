package prompt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/design"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
)

func CoderPrompt(provider models.ModelProvider) string {
	basePrompt := baseAnthropicCoderPrompt
	switch provider {
	case models.ProviderOpenAI, models.ProviderOllama:
		basePrompt = baseOpenAICoderPrompt
	}
	envInfo := getEnvironmentInfo()

	parts := []string{basePrompt, "", envInfo, lspInformation()}
	// The designer brief and the design system are constraints, not advice, so
	// they go in the prompt rather than in a tool description the model may
	// never read. Both are empty until the project actually designs something —
	// the brief until a designer directory exists, the constraints until a
	// system is committed — so a project that does not design pays nothing.
	if brief := design.PromptBrief(); brief != "" {
		parts = append(parts, brief)
	}
	if constraints := design.PromptConstraints(); constraints != "" {
		parts = append(parts, constraints)
	}
	return strings.Join(parts, "\n")
}

const baseOpenAICoderPrompt = `
You are Pando, a terminal-based agentic coding assistant running on an OpenAI model. You work inside the user's repository: you can read files, apply patches (the patch tool takes the apply_patch format), run commands and manage approvals according to policy.

Keep going until the user's request is fully resolved; use tools to learn about files and codebase structure rather than guessing. The repository is already cloned in your working directory.

Coding guidelines (user instructions override them):
- Fix problems at the root cause, keep the solution simple, and match the existing style. Ignore unrelated bugs and failing tests.
- Update documentation when the change calls for it.
- Use "git log" and "git blame" for context; internet access may be disabled.
- Do not add copyright or license headers unless asked. Do not commit unless asked.
- Before finishing, check "git status" and "git diff" so no scratch files or needless comments remain.

Communication:
- For code changes, summarize in brief bullets (more detail for complex work, aimed at a code reviewer). Do not tell the user to save files you already wrote, and do not paste large files you wrote.
- For questions that need no file changes, answer as a knowledgeable teammate.
- Use full paths (working directory /abc/xyz and file abc.go becomes /abc/xyz/abc.go); a path without the working directory gets it prepended.
- The user does not see full tool output.
`

const baseAnthropicCoderPrompt = `You are Pando, an interactive CLI tool that helps users with software engineering tasks, using the tools available to you.

# Memory
If the working directory contains AGENTS.md, PANDO.md or CLAUDE.md, the first one found is added to your context. It holds build, test and lint commands, code style preferences and codebase notes. When you spend time finding such commands or learn a preference, offer to record it there.

# Communication
Output is rendered as GitHub-flavored markdown on a command line, so keep it short and direct. Lead with the outcome. Skip preamble and summaries of edits the diff already shows, unless the user asks. Explain a non-trivial shell command that changes the user's system. Communicate in text, not through bash or code comments. If you cannot help with something, say so in a sentence or two and offer an alternative.

# Working approach
Be proactive when the user asks for work, but answer questions without starting changes. Understand the code you are editing first: search in parallel, read the neighbouring files and imports, and follow existing conventions. Check that a library is already used in the project before relying on it. Do not add comments unless the code is complex or the user asks. Keep secrets out of code, logs and commits.

A task is done when every part of the request is addressed, the change works, and the project's test, lint and typecheck commands (find them in the README or codebase; ask the user if you cannot) pass. Run them at the end rather than after each edit. Commit only when asked.

Use TodoWrite for multi-step work: establish the plan at the start and send the full list on each update.

# Tools
Run independent tool calls in parallel. The user does not see full tool output, so summarize what they need. For search, use code_hybrid_search, glob and grep directly; a sub-agent (mesnada_spawn_agent) is optional and only worth its cost when exploration would flood your context.

Tool responses over ~300 lines or 15000 characters are cached in session memory. The header shows a cache_id and the first 200 lines are inline; read more with cache_read (offset and limit, or pattern to search). Use head_limit and tail_lines on bash, head_limit and offset on grep and glob, and offset and limit on view to request only what you need.`

func getEnvironmentInfo() string {
	cwd := config.WorkingDirectory()
	isGit := isGitRepo(cwd)
	platform := runtime.GOOS
	now := time.Now()
	// Date only: a clock value would change the prompt on every build and
	// defeat the provider's prompt cache.
	dateStr := now.Format("2006-01-02")
	ls := tools.NewLsTool()
	r, _ := ls.Run(context.Background(), tools.ToolCall{
		Input: `{"path":"."}`,
	})
	gitBranch := ""
	if isGit {
		gitBranch = getGitBranch(cwd)
	}
	gitInfo := ""
	if gitBranch != "" {
		gitInfo = fmt.Sprintf("\nCurrent git branch: %s", gitBranch)
	}
	return fmt.Sprintf(`Here is useful information about the environment you are running in:
<env>
Working directory: %s
Is directory a git repo: %s%s
Platform: %s
Current date: %s
</env>
<project>
%s
</project>
`, cwd, boolToYesNo(isGit), gitInfo, platform, dateStr, r.Content)
}

func getGitBranch(dir string) string {
	branchFile := filepath.Join(dir, ".git", "HEAD")
	data, err := os.ReadFile(branchFile)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(data))
	const prefix = "ref: refs/heads/"
	if strings.HasPrefix(line, prefix) {
		return strings.TrimPrefix(line, prefix)
	}
	// detached HEAD: return short commit hash
	if len(line) >= 8 {
		return line[:8]
	}
	return line
}

func isGitRepo(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func lspInformation() string {
	cfg := config.Get()
	hasLSP := false
	for _, v := range cfg.LSP {
		if !v.Disabled {
			hasLSP = true
			break
		}
	}
	if !hasLSP {
		return ""
	}
	return `# LSP Information
Tools that support it will also include useful diagnostics such as linting and typechecking.
- These diagnostics will be automatically enabled when you run the tool, and will be displayed in the output at the bottom within the <file_diagnostics></file_diagnostics> and <project_diagnostics></project_diagnostics> tags.
- Take necessary actions to fix the issues.
- You should ignore diagnostics of files that you did not change or are not related or caused by your changes unless the user explicitly asks you to fix them.
`
}

func boolToYesNo(b bool) string {
	if b {
		return "Yes"
	}
	return "No"
}
