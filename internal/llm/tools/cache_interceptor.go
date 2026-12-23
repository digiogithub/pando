package tools

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// CacheThresholdBytes is the minimum response size to trigger auto-caching.
	CacheThresholdBytes = 15000
	// CacheThresholdLines is the minimum line count to trigger auto-caching.
	CacheThresholdLines = 300
	// CachePreviewLines is the number of lines shown inline when a response is cached.
	CachePreviewLines = 200
	// CachePreviewMaxBytes is the byte budget of the inline preview.
	CachePreviewMaxBytes = 16 * 1024
	// CachePreviewMaxLineChars is the longest line kept verbatim in the preview.
	CachePreviewMaxLineChars = 2000
	// ViewCacheThresholdBytes is the size above which a `view` result is cached.
	// `view` is exempt from the line threshold (it has its own caps) and only
	// hits this byte safety net.
	ViewCacheThresholdBytes = 256 * 1024
)

// cacheBypassTools lists tool names that should never be auto-cached.
// These tools return small confirmations, errors, or are the cache tool itself.
var cacheBypassTools = map[string]bool{
	"edit":            true,
	"write":           true,
	"patch":           true,
	CacheReadToolName: true,
	"bash":            false, // bash CAN be large, allow caching
}

// InterceptToolResponse checks if a tool response exceeds caching thresholds.
// If so, it stores the full content in the session cache and returns a compact
// reference containing the first CachePreviewLines lines and a cache_id.
// If below thresholds or cache is unavailable, the response is returned unchanged.
func InterceptToolResponse(
	cache *SessionCache,
	toolCallID string,
	toolName string,
	response ToolResponse,
) ToolResponse {
	// Never cache errors
	if response.IsError {
		return response
	}

	// Never cache image responses
	if response.Type == ToolResponseTypeImage {
		return response
	}

	// Check bypass list
	if bypass, exists := cacheBypassTools[toolName]; exists && bypass {
		return response
	}

	// Check cache availability
	if cache == nil {
		return response
	}

	content := response.Content
	contentLen := len(content)
	lineCount := strings.Count(content, "\n") + 1

	if toolName == ViewToolName {
		// view applies its own line caps; only absurdly large output is cached.
		if contentLen < ViewCacheThresholdBytes {
			return response
		}
	} else if contentLen < CacheThresholdBytes && lineCount < CacheThresholdLines {
		return response
	}

	cacheID := cache.Store(toolCallID, toolName, content)
	// Keep the full output beyond this process and the LRU (cache_store.go).
	persistToolOutput(cache, cacheID, toolCallID, toolName, content)

	// Resolve the stored entry for accurate line/byte totals.
	_, meta, err := cache.GetPage(cacheID, 0, 1)
	if err != nil {
		// Cache failed — return original response
		return response
	}

	maxLines := CachePreviewLines
	if toolName == ViewToolName {
		maxLines = int(^uint(0) >> 1)
	}
	preview, shown, truncatedLines := buildCachePreview(content, maxLines)

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf(
		"[Response cached: %d lines, %d bytes → cache_id: %q | tool: %s]\n",
		meta.TotalLines, meta.TotalBytes, cacheID, toolName,
	))
	sb.WriteString(fmt.Sprintf(
		"[Showing lines 1-%d of %d (preview capped at %d bytes, lines cut at %d chars). Page with cache_read(cache_id=%q, offset=N, limit=200) using bounded ranges, or find content with cache_read(cache_id=%q, pattern=\"...\"). Avoid reading the whole output at once.]\n\n",
		shown, meta.TotalLines, CachePreviewMaxBytes, CachePreviewMaxLineChars, cacheID, cacheID,
	))
	sb.WriteString(preview)

	if shown < meta.TotalLines {
		sb.WriteString(fmt.Sprintf(
			"\n[%d more lines not shown. Next page: cache_read(cache_id=%q, offset=%d, limit=200)]\n",
			meta.TotalLines-shown, cacheID, shown,
		))
	}
	if truncatedLines > 0 {
		sb.WriteString(fmt.Sprintf(
			"[%d line(s) were cut at %d chars in this preview; the full text is stored under cache_id=%q, fetch the line with cache_read(cache_id=%q, offset=<line-1>, limit=1) or search it with pattern.]\n",
			truncatedLines, CachePreviewMaxLineChars, cacheID, cacheID,
		))
	}

	compactResponse := NewTextResponse(sb.String())
	if response.Metadata != "" {
		compactResponse.Metadata = response.Metadata
	}
	return compactResponse
}

// buildCachePreview returns the leading lines of content within maxLines, the
// CachePreviewMaxBytes budget and the per-line character cap. It returns the
// preview text, the number of lines fully or partially shown, and how many of
// them were cut.
func buildCachePreview(content string, maxLines int) (string, int, int) {
	var sb strings.Builder
	shown, cut := 0, 0
	rest := content
	for shown < maxLines {
		var line string
		last := false
		if idx := strings.IndexByte(rest, '\n'); idx >= 0 {
			line, rest = rest[:idx], rest[idx+1:]
		} else {
			line, last = rest, true
		}
		wasCut := false
		if len(line) > CachePreviewMaxLineChars {
			line = truncateUTF8(line, CachePreviewMaxLineChars)
			wasCut = true
		}
		remaining := CachePreviewMaxBytes - sb.Len()
		if shown > 0 && len(line)+1 > remaining {
			break
		}
		if len(line)+1 > remaining { // first line alone exceeds the budget
			line = truncateUTF8(line, remaining)
			wasCut = true
		}
		sb.WriteString(line)
		if wasCut {
			sb.WriteString(" …[line truncated]")
			cut++
		}
		sb.WriteByte('\n')
		shown++
		if last {
			break
		}
	}
	return sb.String(), shown, cut
}

func truncateUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
