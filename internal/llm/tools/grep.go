package tools

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/search"
)

type GrepParams struct {
	Pattern     string `json:"pattern"`
	Path        string `json:"path"`
	Include     string `json:"include"`
	LiteralText bool   `json:"literal_text"`
	// Extended parameters
	OutputMode string `json:"output_mode"` // "content" | "files_with_matches" | "count" (default: "files_with_matches")
	Context    int    `json:"context"`     // lines of context before AND after (-C)
	Before     int    `json:"before"`      // lines before match (-B), overrides Context
	After      int    `json:"after"`       // lines after match (-A), overrides Context
	Type       string `json:"type"`        // file type filter: "go", "js", "py", "ts", "rust", etc.
	Multiline  bool   `json:"multiline"`   // enable multiline matching
	HeadLimit  int    `json:"head_limit"`  // cap total results (0 = use default 100)
	Offset     int    `json:"offset"`      // skip first N results for pagination
}

type grepMatch struct {
	path      string
	modTime   time.Time
	lineNum   int
	lineText  string
	isContext bool
}

type GrepResponseMetadata struct {
	NumberOfMatches int  `json:"number_of_matches"`
	Truncated       bool `json:"truncated"`
}

type grepTool struct{}

const (
	GrepToolName    = "grep"
	grepDescription = `Regex content search (ripgrep-style semantics, Go regexp syntax), recursive from path. Skips binary and hidden files.

output_mode: "files_with_matches" (default; file paths, newest first), "content" (matching lines, with context/before/after), "count" (matches per file).
Filter files with include (glob such as "*.go" or "*.{ts,tsx}") or type (go, js, ts, py, rust, ...; takes precedence over include). Set literal_text=true to search plain text. multiline=true lets patterns span lines.
Output is capped at head_limit results (default 100; paginate with offset); matched lines longer than 500 characters are truncated; responses over 300 lines are cached, read further pages with cache_read.`
)

func NewGrepTool() BaseTool {
	return &grepTool{}
}

func (g *grepTool) Info() ToolInfo {
	return ToolInfo{
		Name:        GrepToolName,
		Description: grepDescription,
		Parameters: map[string]any{
			"pattern": map[string]any{
				"type":        "string",
				"description": "The regex pattern to search for in file contents",
			},
			"path": map[string]any{
				"type":        "string",
				"description": "The directory to search in. Defaults to the current working directory.",
			},
			"include": map[string]any{
				"type":        "string",
				"description": "File pattern to include in the search (e.g. \"*.js\", \"*.{ts,tsx}\"). Superseded by type if both are set.",
			},
			"literal_text": map[string]any{
				"type":        "boolean",
				"description": "If true, the pattern will be treated as literal text with special regex characters escaped. Default is false.",
			},
			"output_mode": map[string]any{
				"type":        "string",
				"description": "Output mode: \"files_with_matches\" (default, returns file paths), \"content\" (returns matching lines with context), \"count\" (returns match count per file)",
			},
			"context": map[string]any{
				"type":        "integer",
				"description": "Number of context lines to show before and after each match (like -C in grep). Only used when output_mode is \"content\".",
			},
			"before": map[string]any{
				"type":        "integer",
				"description": "Number of context lines to show before each match (like -B in grep). Overrides context. Only used when output_mode is \"content\".",
			},
			"after": map[string]any{
				"type":        "integer",
				"description": "Number of context lines to show after each match (like -A in grep). Overrides context. Only used when output_mode is \"content\".",
			},
			"type": map[string]any{
				"type":        "string",
				"description": "File type filter. Restricts search to files matching the type's extensions. Common values: go, js, ts, py, rust, c, cpp, java, json, yaml, toml, md, sh, sql, html, css, docker. Takes precedence over include pattern.",
			},
			"multiline": map[string]any{
				"type":        "boolean",
				"description": "Enable multiline matching mode. When true, the pattern can match across multiple lines.",
			},
			"head_limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of results to return. Defaults to 100. Use with offset for pagination.",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Skip the first N results. Used with head_limit for pagination.",
			},
		},
		Required: []string{"pattern"},
	}
}

// escapeRegexPattern escapes special regex characters so they're treated as literal characters
func escapeRegexPattern(pattern string) string {
	specialChars := []string{"\\", ".", "+", "*", "?", "(", ")", "[", "]", "{", "}", "^", "$", "|"}
	escaped := pattern

	for _, char := range specialChars {
		escaped = strings.ReplaceAll(escaped, char, "\\"+char)
	}

	return escaped
}

func (g *grepTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params GrepParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse(fmt.Sprintf("error parsing parameters: %s", err)), nil
	}

	if params.Pattern == "" {
		return NewTextErrorResponse("pattern is required"), nil
	}

	logging.Debug("grep tool called",
		"pattern", params.Pattern,
		"path", params.Path,
		"include", params.Include,
		"literalText", params.LiteralText,
		"outputMode", params.OutputMode,
		"type", params.Type,
		"headLimit", params.HeadLimit,
		"offset", params.Offset,
	)

	// If literal_text is true, escape the pattern
	searchPattern := params.Pattern
	if params.LiteralText {
		searchPattern = escapeRegexPattern(params.Pattern)
	}

	searchPath := params.Path
	if searchPath == "" {
		searchPath = config.WorkingDirectory()
	} else {
		searchPath = resolveToolPath(searchPath)
	}

	// Resolve context lines: Before/After override Context
	beforeCtx := params.Before
	afterCtx := params.After
	if params.Context > 0 && beforeCtx == 0 {
		beforeCtx = params.Context
	}
	if params.Context > 0 && afterCtx == 0 {
		afterCtx = params.Context
	}

	// Resolve output mode
	outputMode := search.OutputModeFiles
	switch params.OutputMode {
	case "content":
		outputMode = search.OutputModeContent
	case "count":
		outputMode = search.OutputModeCount
	}

	// Resolve limit
	limit := 100
	if params.HeadLimit > 0 {
		limit = params.HeadLimit
	}

	// Compile the regex pattern (cached for session reuse)
	regex, err := getOrCompileRegex(searchPattern)
	if err != nil {
		return NewTextErrorResponse(fmt.Sprintf("invalid regex pattern: %s", err)), nil
	}

	ignoreMatcher, _ := search.LoadIgnoreFiles(searchPath)

	// Collect extra results to support offset slicing after the walk
	collectLimit := limit + params.Offset

	opts := search.WalkOptions{
		RootPath:      searchPath,
		Pattern:       regex,
		IncludeGlob:   params.Include,
		TypeFilter:    params.Type,
		IgnoreMatcher: ignoreMatcher,
		MaxResults:    collectLimit,
		SearchOpts: search.SearchOptions{
			Pattern:    regex,
			OutputMode: outputMode,
			BeforeCtx:  beforeCtx,
			AfterCtx:   afterCtx,
			Multiline:  params.Multiline,
		},
	}

	fileMatches, truncated, err := search.SearchFiles(ctx, opts)
	if err != nil {
		return ToolResponse{}, fmt.Errorf("error searching files: %w", err)
	}

	// Apply offset and re-cap to limit
	if params.Offset > 0 {
		if params.Offset >= len(fileMatches) {
			fileMatches = nil
		} else {
			fileMatches = fileMatches[params.Offset:]
		}
	}
	if len(fileMatches) > limit {
		fileMatches = fileMatches[:limit]
		truncated = true
	}

	logging.Debug("grep completed", "fileCount", len(fileMatches), "truncated", truncated)

	output := formatGrepOutput(fileMatches, outputMode, truncated)

	// Count total match lines for metadata
	totalMatches := 0
	for _, fm := range fileMatches {
		switch outputMode {
		case search.OutputModeCount:
			totalMatches += fm.Count
		case search.OutputModeContent:
			for _, lm := range fm.Lines {
				if !lm.IsContext {
					totalMatches++
				}
			}
		default:
			if len(fm.Lines) > 0 {
				totalMatches++
			} else {
				totalMatches++
			}
		}
	}

	return WithResponseMetadata(
		NewTextResponse(output),
		GrepResponseMetadata{
			NumberOfMatches: totalMatches,
			Truncated:       truncated,
		},
	), nil
}

// formatGrepOutput formats the search results depending on output mode.
func formatGrepOutput(fileMatches []search.FileMatch, mode search.OutputMode, truncated bool) string {
	if len(fileMatches) == 0 {
		return "No files found"
	}

	var sb strings.Builder

	switch mode {
	case search.OutputModeContent:
		sb.WriteString(fmt.Sprintf("Found %d file(s) with matches\n\n", len(fileMatches)))
		for _, fm := range fileMatches {
			sb.WriteString(fmt.Sprintf("%s:\n", fm.Path))
			for _, lm := range fm.Lines {
				if lm.IsContext {
					sb.WriteString(fmt.Sprintf("  %d-  %s\n", lm.LineNum, truncateGrepLine(lm.Text)))
				} else {
					sb.WriteString(fmt.Sprintf("  %d: >%s\n", lm.LineNum, truncateGrepLine(lm.Text)))
				}
			}
			sb.WriteString("\n")
		}

	case search.OutputModeCount:
		total := 0
		for _, fm := range fileMatches {
			sb.WriteString(fmt.Sprintf("%s: %d matches\n", fm.Path, fm.Count))
			total += fm.Count
		}
		sb.WriteString(fmt.Sprintf("\nTotal: %d matches in %d files\n", total, len(fileMatches)))

	default: // OutputModeFiles
		sb.WriteString(fmt.Sprintf("Found %d file(s) with matches\n", len(fileMatches)))
		for _, fm := range fileMatches {
			sb.WriteString(fm.Path + "\n")
		}
	}

	if truncated {
		sb.WriteString("\n(Results are truncated. Consider using a more specific path or pattern, or use head_limit/offset for pagination.)")
	}

	return sb.String()
}

// maxGrepLineChars caps each matched line shown in content mode.
const maxGrepLineChars = 500

func truncateGrepLine(line string) string {
	if len(line) <= maxGrepLineChars {
		return line
	}
	cut := maxGrepLineChars
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return fmt.Sprintf("%s... [line truncated, %d chars total]", line[:cut], len(line))
}
