package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	nurl "net/url"
	"strings"
	"sync/atomic"

	readability "codeberg.org/readeck/go-readability/v2"
	"codeberg.org/readeck/go-readability/v2/render"
	"github.com/digiogithub/pando/internal/logging"
)

// ─── Main-content extraction ───────────────────────────────────────────────

// fetchMinExtractedChars is the least visible text an extracted article must
// keep; below it the extraction is considered a miss and the full page is
// converted instead (tiny pages, link lists, app shells).
const fetchMinExtractedChars = 250

// fetchProcessOptions carries the per-call options that change how an HTML
// body is turned into text.
type fetchProcessOptions struct {
	pageURL string // resolves relative links in the extracted article
	raw     bool   // skip main-content extraction
}

// extractionMode names the HTML handling of a fetch, for the cache key.
func (o fetchProcessOptions) extractionMode() string {
	if o.raw {
		return "raw"
	}
	return "main"
}

// pageHTMLForConversion returns the HTML to convert to Markdown or text: the
// page's main content when extraction succeeds and raw mode is off, the
// cleaned full page otherwise.
func pageHTMLForConversion(body []byte, opts fetchProcessOptions) string {
	if !opts.raw {
		if main, ok := extractMainContent(body, opts.pageURL); ok {
			return main
		}
	}
	return string(cleanHTMLContent(body, defaultHTMLCleaningOptions()))
}

// extractMainContent runs a readability pass (Mozilla Readability port) over
// the page and returns the article HTML, headed by its title. ok is false
// when the parser fails or keeps too little text to be trusted.
func extractMainContent(body []byte, pageURL string) (string, bool) {
	var u *nurl.URL
	if pageURL != "" {
		if parsed, err := nurl.Parse(pageURL); err == nil {
			u = parsed
		}
	}
	article, err := readability.FromReader(bytes.NewReader(body), u)
	if err != nil || article.Node == nil {
		if err != nil {
			logging.Debug("fetch: main-content extraction failed, using full page", "url", pageURL, "error", err)
		}
		return "", false
	}
	text := strings.TrimSpace(render.InnerText(article.Node))
	if len([]rune(text)) < fetchMinExtractedChars {
		return "", false
	}
	var buf strings.Builder
	if title := strings.TrimSpace(article.Title()); title != "" && !strings.HasPrefix(text, title) {
		buf.WriteString("<h1>" + html.EscapeString(title) + "</h1>\n")
	}
	if err := article.RenderHTML(&buf); err != nil {
		return "", false
	}
	return buf.String(), true
}

// ─── Prompt-based extraction ───────────────────────────────────────────────

// FetchPromptRunner answers prompt over the fetched content with a small
// model and returns the answer. It returns ErrFetchPromptUnavailable when no
// such model is configured.
type FetchPromptRunner func(ctx context.Context, prompt, content string) (string, error)

// ErrFetchPromptUnavailable reports that no small model can answer a fetch
// prompt; the fetch then returns the content itself.
var ErrFetchPromptUnavailable = errors.New("no fetch or summarizer model configured")

var fetchPromptRunner atomic.Pointer[FetchPromptRunner]

// SetFetchPromptRunner registers the runner used by the fetch tool's prompt
// parameter. The agent package registers one backed by the fetch agent model
// (falling back to the summarizer model).
func SetFetchPromptRunner(r FetchPromptRunner) {
	if r == nil {
		fetchPromptRunner.Store(nil)
		return
	}
	fetchPromptRunner.Store(&r)
}

const (
	// fetchPromptMaxInput caps the content handed to the small model.
	fetchPromptMaxInput = 100_000
	// fetchPromptMaxAnswer caps the model's answer.
	fetchPromptMaxAnswer = 20_000
)

// answerPrompt runs prompt over the fetched content. Without a runner, or
// when the model fails, the content is returned (capped) with a note.
func (t *fetchTool) answerPrompt(ctx context.Context, url, prompt string, resp ToolResponse, maxLength int) ToolResponse {
	runner := t.promptRunner
	if runner == nil {
		if r := fetchPromptRunner.Load(); r != nil {
			runner = *r
		}
	}
	withNote := func(note string) ToolResponse {
		out := applyFetchMaxLength(resp, maxLength)
		out.Content = "[" + note + " Returning the page content instead.]\n\n" + out.Content
		return out
	}
	if runner == nil {
		return withNote("prompt ignored: " + ErrFetchPromptUnavailable.Error() + ".")
	}

	content := resp.Content
	if len(content) > fetchPromptMaxInput {
		content = truncateUTF8(content, fetchPromptMaxInput) + "\n\n... [content truncated] ..."
	}
	answer, err := runner(ctx, prompt, content)
	if err != nil {
		if ctx.Err() != nil {
			return NewTextErrorResponse("fetch prompt cancelled: " + ctx.Err().Error())
		}
		if errors.Is(err, ErrFetchPromptUnavailable) {
			return withNote("prompt ignored: " + ErrFetchPromptUnavailable.Error() + ".")
		}
		logging.Debug("fetch: prompt extraction failed", "url", url, "error", err)
		return withNote(fmt.Sprintf("prompt failed: %v.", err))
	}
	answer = strings.TrimSpace(answer)
	if len(answer) > fetchPromptMaxAnswer {
		answer = truncateUTF8(answer, fetchPromptMaxAnswer) + "\n\n... [answer truncated] ..."
	}
	return applyFetchMaxLength(NewTextResponse("URL: "+url+"\n\n"+answer), maxLength)
}
