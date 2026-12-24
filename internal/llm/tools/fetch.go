package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	md "github.com/JohannesKaufmann/html-to-markdown"
	"github.com/PuerkitoBio/goquery"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/convert"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/permission"
)

type FetchParams struct {
	URL       string `json:"url"`
	Format    string `json:"format"`
	Timeout   int    `json:"timeout,omitempty"`
	Browser   string `json:"browser,omitempty"`
	MaxLength int    `json:"max_length,omitempty"` // Max chars to return (0 = no limit beyond defaults)
	// Raw skips main-content extraction and converts the whole HTML page.
	Raw bool `json:"raw,omitempty"`
	// Prompt, when set, is answered over the fetched content by the small
	// (summarizer) model instead of returning the content itself.
	Prompt string `json:"prompt,omitempty"`
}

type FetchPermissionsParams struct {
	URL     string `json:"url"`
	Format  string `json:"format"`
	Timeout int    `json:"timeout,omitempty"`
	Browser string `json:"browser,omitempty"`
}

type fetchTool struct {
	client      *http.Client
	permissions permission.Service
	cache       *fetchCache
	// newBrowser resolves a browser backend by name ("auto" picks the first
	// available). Overridable in tests.
	newBrowser func(name string) (fetchBrowser, error)
	// promptRunner answers the prompt parameter; nil uses the runner
	// registered with SetFetchPromptRunner. Overridable in tests.
	promptRunner FetchPromptRunner
}

const fetchUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

const (
	FetchToolName        = "fetch"
	fetchToolDescription = `Fetches a URL and returns its content (HTML pages as Markdown/text, JSON pretty-printed, PDF/Office converted to Markdown).

USAGE:
- url (http/https) and format: markdown, text, html, json or auto.
- HTML pages are reduced to their main content (readability: navigation, headers, footers, sidebars, scripts and cookie banners removed); it falls back to the full page when too little text is found. Set raw=true to convert the full page instead. format=html always returns the unmodified HTML.
- prompt: optional question or instruction about the page. The content is processed by the configured small (summarizer) model and only its answer is returned, with the URL. Without a summarizer model the content is returned with a note.
- browser: auto (default: plain HTTP first, headless Chrome/Firefox/curl fallback only for JavaScript-rendered or blocked pages), http, chrome, firefox or curl.
- max_length caps the returned characters (default 50000, -1 for no limit); timeout in seconds (max 120).

NOTES:
- Results are cached in memory for 15 minutes per URL, format, browser and extraction mode.
- Maximum download size is configurable (default 10MB); binary content that cannot be converted is reported, not dumped.
- Browser modes need the corresponding binary installed; some sites still block automated requests.`
)

func NewFetchTool(permissions permission.Service) BaseTool {
	return &fetchTool{
		client: &http.Client{
			Timeout: 30 * time.Second,
		},
		permissions: permissions,
		cache:       newFetchCache(),
		newBrowser: func(name string) (fetchBrowser, error) {
			if name == "auto" {
				return getDefaultFetchBrowser()
			}
			return newFetchBrowser(name)
		},
	}
}

func (t *fetchTool) Info() ToolInfo {
	return ToolInfo{
		Name:        FetchToolName,
		Description: fetchToolDescription,
		Parameters: map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "The URL to fetch content from",
			},
			"format": map[string]any{
				"type":        "string",
				"description": "The format to return the content in (text, markdown, html, json, or auto)",
				"enum":        []string{"text", "markdown", "html", "json", "auto"},
			},
			"timeout": map[string]any{
				"type":        "number",
				"description": "Optional timeout in seconds (max 120)",
			},
			"browser": map[string]any{
				"type":        "string",
				"description": "Browser backend to use for fetching (auto, http, chrome, firefox, curl). Default is auto: plain HTTP first, headless browser only for JS-rendered or blocked pages.",
				"enum":        []string{"auto", "http", "chrome", "firefox", "curl"},
			},
			"raw": map[string]any{
				"type":        "boolean",
				"description": "Skip main-content extraction for HTML pages and convert the full page. Default false.",
			},
			"prompt": map[string]any{
				"type":        "string",
				"description": "Optional question or instruction answered over the fetched content by the small model; only the answer is returned.",
			},
			"max_length": map[string]any{
				"type":        "integer",
				"description": "Maximum number of characters to return from the fetched content. Defaults to 50000 when omitted; pass a larger value to read more, or -1 for no limit.",
			},
		},
		Required: []string{"url", "format"},
	}
}

func (t *fetchTool) Run(ctx context.Context, call ToolCall) (ToolResponse, error) {
	var params FetchParams
	if err := DecodeToolInput(call.Input, &params); err != nil {
		return NewTextErrorResponse("Failed to parse fetch parameters: " + err.Error()), nil
	}

	if params.URL == "" {
		return NewTextErrorResponse("URL parameter is required"), nil
	}

	format := strings.ToLower(params.Format)
	if format != "text" && format != "markdown" && format != "html" && format != "json" && format != "auto" {
		return NewTextErrorResponse("Format must be one of: text, markdown, html, json, auto"), nil
	}

	if !strings.HasPrefix(params.URL, "http://") && !strings.HasPrefix(params.URL, "https://") {
		return NewTextErrorResponse("URL must start with http:// or https://"), nil
	}

	logging.Debug("fetch tool called", "url", params.URL, "format", params.Format, "timeout", params.Timeout)

	sessionID, messageID := GetContextValues(ctx)
	if sessionID == "" || messageID == "" {
		return ToolResponse{}, fmt.Errorf("session ID and message ID are required for creating a new file")
	}

	browserMode := strings.ToLower(strings.TrimSpace(params.Browser))
	if browserMode == "" {
		browserMode = "auto"
	}

	if !t.permissions.Request(fetchPermissionRequest(sessionID, params, browserMode)) {
		return ToolResponse{}, permission.ErrorPermissionDenied
	}

	reqTimeout := 30 * time.Second
	if params.Timeout > 0 {
		maxTimeout := 120
		if params.Timeout > maxTimeout {
			params.Timeout = maxTimeout
		}
		reqTimeout = time.Duration(params.Timeout) * time.Second
	}

	maxSizeMB := 10 // default
	if cfg := config.Get(); cfg != nil && cfg.InternalTools.FetchMaxSizeMB > 0 {
		maxSizeMB = cfg.InternalTools.FetchMaxSizeMB
	}
	maxSize := int64(maxSizeMB) * 1024 * 1024

	opts := fetchProcessOptions{pageURL: params.URL, raw: params.Raw}
	cacheKey := fetchCacheKey(params.URL, format, browserMode, opts.extractionMode())
	resp, ok := t.cache.get(cacheKey)
	if ok {
		logging.Debug("fetch cache hit", "url", params.URL)
	} else {
		var err error
		resp, err = t.fetchOnce(ctx, params.URL, format, browserMode, reqTimeout, maxSize, opts)
		if err != nil {
			return ToolResponse{}, err
		}
		if !resp.IsError {
			t.cache.put(cacheKey, resp)
		}
	}
	if prompt := strings.TrimSpace(params.Prompt); prompt != "" && !resp.IsError {
		return t.answerPrompt(ctx, params.URL, prompt, resp, params.MaxLength), nil
	}
	return applyFetchMaxLength(resp, params.MaxLength), nil
}

// fetchCacheKey identifies one cached fetch result. The extraction mode is
// part of the key so a raw and an extracted fetch of the same page never
// share an entry; the prompt is not, since its answer is not cached.
func fetchCacheKey(url, format, browserMode, extractionMode string) string {
	return url + "\x00" + format + "\x00" + browserMode + "\x00" + extractionMode
}

// fetchOnce performs the fetch with the requested backend. In auto mode plain
// HTTP goes first and a headless browser is only used when the response looks
// JS-rendered or blocked.
// fetchPermissionRequest is the permission request Run raises for one fetch.
// PermissionPreGranted checks the same request, so the two can never disagree
// on its scope (tool, action, session, path).
func fetchPermissionRequest(sessionID string, params FetchParams, browserMode string) permission.CreatePermissionRequest {
	return permission.CreatePermissionRequest{
		SessionID:   sessionID,
		Path:        config.WorkingDirectory(),
		ToolName:    FetchToolName,
		Action:      "fetch",
		Description: fmt.Sprintf("Fetch content from URL: %s (browser: %s)", params.URL, browserMode),
		Params: FetchPermissionsParams{
			URL:     params.URL,
			Format:  params.Format,
			Timeout: params.Timeout,
			Browser: params.Browser,
		},
	}
}

// PermissionPreGranted implements PermissionPrechecker: the fetch would be
// allowed without a prompt (auto-approve, yolo or an "allow for session"
// grant). The automatic grant does not depend on the URL, so the call's input
// is not needed.
func (t *fetchTool) PermissionPreGranted(ctx context.Context, _ ToolCall) bool {
	sessionID, _ := GetContextValues(ctx)
	return permissionPreGranted(t.permissions, fetchPermissionRequest(sessionID, FetchParams{}, ""))
}

func (t *fetchTool) fetchOnce(ctx context.Context, url, format, browserMode string, timeout time.Duration, maxSize int64, opts fetchProcessOptions) (ToolResponse, error) {
	browserFetch := func(b fetchBrowser) (ToolResponse, error) {
		logging.Debug("fetch tool using browser", "url", url, "browser", b.Name())
		body, err := fetchWithBrowser(ctx, b, url, timeout)
		if err != nil {
			return ToolResponse{}, err
		}
		if int64(len(body)) > maxSize {
			body = body[:maxSize]
		}
		return processFetchedBody(body, sniffContentType(body), format, opts)
	}

	if browserMode != "http" && browserMode != "auto" {
		b, err := t.newBrowser(browserMode)
		if err != nil {
			return NewTextErrorResponse(fmt.Sprintf("Browser %q not available: %v", browserMode, err)), nil
		}
		resp, err := browserFetch(b)
		if err != nil {
			if ctx.Err() != nil {
				return ToolResponse{}, ctx.Err()
			}
			return NewTextErrorResponse(fmt.Sprintf("Browser fetch failed: %v", err)), nil
		}
		return resp, nil
	}

	// Plain HTTP first (also the only path for browser=http).
	page, err := t.httpFetch(ctx, url, timeout, maxSize)
	if err != nil {
		if ctx.Err() != nil {
			return ToolResponse{}, ctx.Err()
		}
		if browserMode == "auto" {
			if b, berr := t.newBrowser("auto"); berr == nil {
				if resp, berr := browserFetch(b); berr == nil {
					return resp, nil
				}
			}
		}
		return ToolResponse{}, fmt.Errorf("failed to fetch URL: %w", err)
	}

	needBrowser := false
	if browserMode == "auto" {
		switch page.status {
		case http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusUnauthorized:
			needBrowser = true
		case http.StatusOK:
			if kind, _ := classifyContent(page.contentType, page.body); kind == contentHTML && looksJSRendered(page.body) {
				needBrowser = true
			}
		}
	}
	if needBrowser {
		if b, berr := t.newBrowser("auto"); berr == nil {
			if resp, berr := browserFetch(b); berr == nil && !resp.IsError {
				return resp, nil
			} else if berr != nil {
				logging.Debug("browser fallback failed, using plain http result", "error", berr)
			}
		}
	}

	logging.Debug("fetch completed", "url", url, "statusCode", page.status, "contentLength", len(page.body), "contentType", page.contentType)
	if page.status < 200 || page.status > 299 {
		return NewTextErrorResponse(fmt.Sprintf("Request failed with status code: %d%s", page.status, errorExcerpt(page))), nil
	}
	return processFetchedBody(page.body, page.contentType, format, opts)
}

type fetchedPage struct {
	body        []byte
	contentType string
	status      int
}

func (t *fetchTool) httpFetch(ctx context.Context, url string, timeout time.Duration, maxSize int64) (*fetchedPage, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("User-Agent", fetchUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json;q=0.9,text/plain;q=0.9,*/*;q=0.8")

	// No explicit Accept-Encoding: net/http negotiates gzip and decodes it.
	resp, err := t.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSize))
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}
	return &fetchedPage{body: body, contentType: resp.Header.Get("Content-Type"), status: resp.StatusCode}, nil
}

func errorExcerpt(p *fetchedPage) string {
	kind, _ := classifyContent(p.contentType, p.body)
	if kind != contentHTML && kind != contentText && kind != contentJSON {
		return ""
	}
	s := string(p.body)
	if kind == contentHTML {
		if txt, err := extractTextFromHTML(s); err == nil {
			s = txt
		}
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "\n\n" + truncateUTF8(s, 500)
}

// ─── Content classification ────────────────────────────────────────────────

type contentKind int

const (
	contentText contentKind = iota
	contentHTML
	contentJSON
	contentBinary
)

// sniffContentType guesses the content type of a body without header info.
func sniffContentType(body []byte) string {
	if isJSONContent(body) {
		return "application/json"
	}
	return http.DetectContentType(body)
}

// classifyContent decides how a body must be handled from its Content-Type,
// sniffing the bytes when the header is missing or generic.
func classifyContent(contentType string, body []byte) (contentKind, string) {
	mt := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	if mt == "" || mt == "application/octet-stream" || mt == "binary/octet-stream" {
		if isJSONContent(body) && json.Valid(body) {
			return contentJSON, "application/json"
		}
		mt = strings.ToLower(strings.SplitN(http.DetectContentType(body), ";", 2)[0])
	}
	switch {
	case mt == "application/json" || strings.HasSuffix(mt, "+json"):
		return contentJSON, mt
	case mt == "text/html" || mt == "application/xhtml+xml":
		return contentHTML, mt
	case strings.HasPrefix(mt, "text/"),
		strings.HasSuffix(mt, "+xml"),
		mt == "application/xml",
		mt == "application/javascript",
		mt == "application/x-javascript",
		mt == "application/yaml", mt == "application/x-yaml",
		mt == "application/toml",
		mt == "application/x-sh",
		mt == "application/x-ndjson":
		return contentText, mt
	}
	return contentBinary, mt
}

var convertibleMIMEExt = map[string]string{
	"application/pdf": ".pdf",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   ".docx",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
}

// processFetchedBody converts the raw body into the requested format.
// JSON, plain text, XML and source files are returned raw (JSON pretty
// printed); HTML is converted per format; binary content is summarised or
// converted when a document converter supports it.
func processFetchedBody(body []byte, contentType, format string, opts fetchProcessOptions) (ToolResponse, error) {
	kind, mt := classifyContent(contentType, body)
	content := string(body)

	switch kind {
	case contentBinary:
		if ext, ok := convertibleMIMEExt[mt]; ok {
			md, err := convert.New().ConvertReader(bytes.NewReader(body), "document"+ext)
			if err != nil {
				return NewTextErrorResponse(fmt.Sprintf("Could not convert %s content (%d bytes): %v", mt, len(body), err)), nil
			}
			return NewTextResponse(md), nil
		}
		return NewTextResponse(fmt.Sprintf("[Binary content not shown: %s, %d bytes. Download it with a shell command if you need it.]", mt, len(body))), nil

	case contentJSON:
		if format == "html" || format == "text" {
			return NewTextResponse(content), nil
		}
		resp, _ := formatJSONResponse(body)
		if resp.IsError {
			return NewTextResponse(content), nil // invalid JSON: return as is
		}
		return resp, nil

	case contentHTML:
		switch format {
		case "html":
			return NewTextResponse(content), nil
		case "text":
			text, err := extractTextFromHTML(pageHTMLForConversion(body, opts))
			if err != nil {
				return NewTextErrorResponse("Failed to extract text from HTML: " + err.Error()), nil
			}
			return NewTextResponse(text), nil
		default: // markdown, auto, json
			markdown, err := convertHTMLToMarkdown(pageHTMLForConversion(body, opts))
			if err != nil {
				return NewTextErrorResponse("Failed to convert HTML to Markdown: " + err.Error()), nil
			}
			return NewTextResponse(markdown), nil
		}

	default: // contentText
		if format == "json" && json.Valid(body) {
			return formatJSONResponse(body)
		}
		return NewTextResponse(content), nil
	}
}

// ─── In-memory cache ───────────────────────────────────────────────────────

const (
	fetchCacheTTL     = 15 * time.Minute
	fetchCacheMaxSize = 64
)

type fetchCacheEntry struct {
	resp    ToolResponse
	expires time.Time
}

type fetchCache struct {
	mu      sync.Mutex
	entries map[string]fetchCacheEntry
	now     func() time.Time
}

func newFetchCache() *fetchCache {
	return &fetchCache{entries: map[string]fetchCacheEntry{}, now: time.Now}
}

func (c *fetchCache) get(key string) (ToolResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return ToolResponse{}, false
	}
	if !c.now().Before(e.expires) {
		delete(c.entries, key)
		return ToolResponse{}, false
	}
	return e.resp, true
}

func (c *fetchCache) put(key string, resp ToolResponse) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if len(c.entries) >= fetchCacheMaxSize {
		var oldestKey string
		var oldest time.Time
		for k, e := range c.entries {
			if !now.Before(e.expires) {
				delete(c.entries, k)
				continue
			}
			if oldestKey == "" || e.expires.Before(oldest) {
				oldestKey, oldest = k, e.expires
			}
		}
		if len(c.entries) >= fetchCacheMaxSize && oldestKey != "" {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = fetchCacheEntry{resp: resp, expires: now.Add(fetchCacheTTL)}
}

// DefaultFetchMaxLength is the character cap applied when max_length is omitted (0).
// A negative max_length disables the cap.
const DefaultFetchMaxLength = 50000

// applyFetchMaxLength truncates the response content to maxLength (default DefaultFetchMaxLength).
func applyFetchMaxLength(resp ToolResponse, maxLength int) ToolResponse {
	if maxLength == 0 {
		maxLength = DefaultFetchMaxLength
	}
	if maxLength > 0 && len(resp.Content) > maxLength {
		resp.Content = truncateUTF8(resp.Content, maxLength) + fmt.Sprintf("\n\n... [content truncated at %d chars, %d more chars available] ...", maxLength, len(resp.Content)-maxLength)
	}
	return resp
}

func extractTextFromHTML(html string) (string, error) {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		return "", err
	}

	text := doc.Text()
	text = collapseTextWhitespace(text)

	return text, nil
}

// collapseTextWhitespace normalizes whitespace but keeps line breaks: runs of
// spaces/tabs within a line collapse to one space, blank-line runs collapse to
// a single blank line.
func collapseTextWhitespace(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var out []string
	blank := false
	for _, l := range strings.Split(text, "\n") {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			if blank || len(out) == 0 {
				continue
			}
			blank = true
		} else {
			blank = false
		}
		out = append(out, l)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func convertHTMLToMarkdown(html string) (string, error) {
	converter := md.NewConverter("", true, nil)

	markdown, err := converter.ConvertString(html)
	if err != nil {
		return "", err
	}

	return markdown, nil
}

func isJSONContent(body []byte) bool {
	s := strings.TrimSpace(string(body))
	return strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")
}

func formatJSONResponse(body []byte) (ToolResponse, error) {
	var prettyJSON bytes.Buffer
	if err := json.Indent(&prettyJSON, body, "", "  "); err != nil {
		return NewTextErrorResponse("Failed to format JSON: " + err.Error()), nil
	}
	return NewTextResponse("```json\n" + prettyJSON.String() + "\n```"), nil
}
