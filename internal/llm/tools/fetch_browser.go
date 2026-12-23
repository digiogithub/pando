package tools

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/digiogithub/pando/internal/procgroup"
	"golang.org/x/net/html"
)

// fetchBrowser is an interface for browser-based URL fetching.
type fetchBrowser interface {
	Name() string
	Fetch(ctx context.Context, url string) ([]byte, error)
}

// htmlCleaningOptions configures what elements to remove from fetched HTML.
type htmlCleaningOptions struct {
	KeepHeader   bool
	KeepFooter   bool
	KeepNav      bool
	KeepStyles   bool
	KeepComments bool
}

func defaultHTMLCleaningOptions() *htmlCleaningOptions {
	return &htmlCleaningOptions{
		KeepHeader:   false,
		KeepFooter:   false,
		KeepNav:      false,
		KeepStyles:   false,
		KeepComments: false,
	}
}

// runBrowserCmd runs a browser/curl process bound to ctx: cancelling ctx (tool
// cancel or timeout) kills the whole process group, not just the launcher.
func runBrowserCmd(ctx context.Context, path string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	procgroup.Ensure(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if !procgroup.Kill(cmd.Process.Pid, syscall.SIGKILL) {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	return out, nil
}

// executableFinder locates a binary on PATH, trying each name in order.
type executableFinder struct {
	names []string
}

func (f *executableFinder) find() (string, error) {
	for _, name := range f.names {
		path, err := exec.LookPath(name)
		if err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("no executable found for: %v", f.names)
}

// ─── Chrome ────────────────────────────────────────────────────────────────

type chromeBrowser struct {
	execPath     string
	cleaningOpts *htmlCleaningOptions
}

func newChromeBrowser() (*chromeBrowser, error) {
	finder := &executableFinder{
		names: []string{"google-chrome", "chromium", "chromium-browser"},
	}
	path, err := finder.find()
	if err != nil {
		return nil, err
	}
	return &chromeBrowser{execPath: path, cleaningOpts: defaultHTMLCleaningOptions()}, nil
}

func (c *chromeBrowser) Name() string { return "Chrome/Chromium" }

func (c *chromeBrowser) Fetch(ctx context.Context, url string) ([]byte, error) {
	output, err := runBrowserCmd(ctx, c.execPath,
		"--headless",
		"--disable-gpu",
		"--no-sandbox",
		"--enable-automation",
		"--virtual-time-budget=5000", // allow 5 s for JS execution
		"--dump-dom",
		url,
	)
	if err != nil {
		return nil, fmt.Errorf("chrome execution error: %v", err)
	}
	return cleanBrowserOutput(output, c.cleaningOpts), nil
}

// ─── Firefox ───────────────────────────────────────────────────────────────

type firefoxBrowser struct {
	execPath     string
	cleaningOpts *htmlCleaningOptions
}

func newFirefoxBrowser() (*firefoxBrowser, error) {
	finder := &executableFinder{names: []string{"firefox"}}
	path, err := finder.find()
	if err != nil {
		return nil, err
	}
	return &firefoxBrowser{execPath: path, cleaningOpts: defaultHTMLCleaningOptions()}, nil
}

func (f *firefoxBrowser) Name() string { return "Firefox" }

func (f *firefoxBrowser) Fetch(ctx context.Context, url string) ([]byte, error) {
	output, err := runBrowserCmd(ctx, f.execPath,
		"--headless",
		"--enable-automation",
		"--wait-for-browser",
		"--dump-dom",
		url,
	)
	if err != nil {
		return nil, fmt.Errorf("firefox execution error: %v", err)
	}
	return cleanBrowserOutput(output, f.cleaningOpts), nil
}

// ─── Curl ──────────────────────────────────────────────────────────────────

type curlBrowser struct {
	execPath     string
	cleaningOpts *htmlCleaningOptions
}

func newCurlBrowser() (*curlBrowser, error) {
	finder := &executableFinder{names: []string{"curl"}}
	path, err := finder.find()
	if err != nil {
		return nil, err
	}
	return &curlBrowser{execPath: path, cleaningOpts: defaultHTMLCleaningOptions()}, nil
}

func (c *curlBrowser) Name() string { return "Curl" }

func (c *curlBrowser) Fetch(ctx context.Context, url string) ([]byte, error) {
	output, err := runBrowserCmd(ctx, c.execPath,
		"-L", // follow redirects
		"-s", // silent
		"-A", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
		"--max-time", "30",
		url,
	)
	if err != nil {
		return nil, fmt.Errorf("curl execution error: %v", err)
	}
	return cleanBrowserOutput(output, c.cleaningOpts), nil
}

// ─── Browser factory ───────────────────────────────────────────────────────

// defaultBrowserOrder defines the priority when browser="auto".
var defaultBrowserOrder = []string{"chrome", "firefox", "curl"}

// newFetchBrowser creates a browser instance by name.
func newFetchBrowser(name string) (fetchBrowser, error) {
	switch strings.ToLower(name) {
	case "chrome", "chromium":
		return newChromeBrowser()
	case "firefox":
		return newFirefoxBrowser()
	case "curl":
		return newCurlBrowser()
	default:
		return nil, fmt.Errorf("unsupported browser: %q", name)
	}
}

// getDefaultFetchBrowser tries browsers in order and returns the first available.
func getDefaultFetchBrowser() (fetchBrowser, error) {
	var lastErr error
	for _, name := range defaultBrowserOrder {
		b, err := newFetchBrowser(name)
		if err == nil {
			return b, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("no supported browser found: %v", lastErr)
}

// ─── HTML cleaner ──────────────────────────────────────────────────────────

// cleanBrowserOutput cleans browser output only when it is HTML; other
// payloads (curl on a JSON API, plain text) pass through untouched.
func cleanBrowserOutput(out []byte, opts *htmlCleaningOptions) []byte {
	kind, _ := classifyContent("", out)
	if kind != contentHTML {
		return out
	}
	return cleanHTMLContent(out, opts)
}

// cleanHTMLContent parses the HTML and drops script, style, noscript, nav and
// footer elements (and comments, inline event handlers and unsafe hrefs) as
// elements only. Text, including code samples in <pre>/<code>, is never
// rewritten. A <header> is dropped only when it holds no heading.
func cleanHTMLContent(content []byte, opts *htmlCleaningOptions) []byte {
	doc, err := html.Parse(bytes.NewReader(content))
	if err != nil {
		return content // return original if parsing fails
	}

	var buf bytes.Buffer
	walkHTMLNode(&buf, doc, opts)
	return buf.Bytes()
}

// voidHTMLElements are elements that must not have closing tags.
var voidHTMLElements = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true,
	"hr": true, "img": true, "input": true, "link": true, "meta": true,
	"param": true, "source": true, "track": true, "wbr": true,
}

func walkHTMLNode(w io.Writer, n *html.Node, opts *htmlCleaningOptions) bool {
	if n.Type == html.ElementNode {
		if skipHTMLNode(n, opts) {
			return false
		}
		removeEventAttributes(n)
		if !opts.KeepStyles {
			removeStyleAttribute(n)
		}
		if n.Data == "a" {
			sanitizeJSHref(n)
		}
	}

	if n.Type == html.ElementNode {
		io.WriteString(w, "<"+n.Data)
		for _, attr := range n.Attr {
			io.WriteString(w, " "+attr.Key+"=\""+html.EscapeString(attr.Val)+"\"")
		}
		if voidHTMLElements[n.Data] {
			io.WriteString(w, "/>")
			return true
		}
		io.WriteString(w, ">")
	} else if n.Type == html.TextNode {
		io.WriteString(w, html.EscapeString(n.Data))
	} else if n.Type == html.CommentNode && opts.KeepComments {
		io.WriteString(w, "<!--"+n.Data+"-->")
	}

	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkHTMLNode(w, c, opts)
	}

	if n.Type == html.ElementNode && !voidHTMLElements[n.Data] {
		io.WriteString(w, "</"+n.Data+">")
	}
	return true
}

func skipHTMLNode(n *html.Node, opts *htmlCleaningOptions) bool {
	switch n.Data {
	case "script", "noscript", "template":
		return true
	case "header":
		return !opts.KeepHeader && !containsHeading(n)
	case "footer":
		return !opts.KeepFooter
	case "nav":
		return !opts.KeepNav
	case "style":
		return !opts.KeepStyles
	}
	return false
}

func containsHeading(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			switch c.Data {
			case "h1", "h2", "h3", "h4", "h5", "h6":
				return true
			}
		}
		if containsHeading(c) {
			return true
		}
	}
	return false
}

// removeEventAttributes drops inline JS handlers (onclick=...) by attribute
// name only; attribute values and text are untouched.
func removeEventAttributes(n *html.Node) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		k := strings.ToLower(a.Key)
		if len(k) > 2 && strings.HasPrefix(k, "on") {
			continue
		}
		kept = append(kept, a)
	}
	n.Attr = kept
}

// looksJSRendered reports whether an HTML page is probably an empty shell that
// needs JavaScript to produce its content.
func looksJSRendered(body []byte) bool {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return false
	}
	var textLen, scripts int
	var noscriptJS, spaRoot bool
	var walk func(n *html.Node, inNoscript bool)
	walk = func(n *html.Node, inNoscript bool) {
		switch n.Type {
		case html.ElementNode:
			switch n.Data {
			case "script":
				scripts++
				return
			case "style", "template":
				return
			case "noscript":
				inNoscript = true
			}
			for _, a := range n.Attr {
				switch {
				case a.Key == "id" && (a.Val == "root" || a.Val == "app" || a.Val == "__next" || a.Val == "__nuxt" || a.Val == "svelte"):
					spaRoot = true
				case a.Key == "ng-app" || a.Key == "data-reactroot":
					spaRoot = true
				}
			}
		case html.TextNode:
			t := strings.TrimSpace(n.Data)
			if inNoscript {
				if strings.Contains(strings.ToLower(t), "javascript") {
					noscriptJS = true
				}
			} else {
				textLen += len(strings.Join(strings.Fields(t), " "))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inNoscript)
		}
	}
	walk(doc, false)

	switch {
	case textLen < 100 && scripts > 0:
		return true
	case textLen < 300 && noscriptJS:
		return true
	case textLen < 500 && spaRoot && scripts > 0:
		return true
	}
	return false
}

func removeStyleAttribute(n *html.Node) {
	for i := 0; i < len(n.Attr); i++ {
		if n.Attr[i].Key == "style" {
			n.Attr = append(n.Attr[:i], n.Attr[i+1:]...)
			i--
		}
	}
}

// unsafeHrefSchemes are the URL schemes that can execute or smuggle content
// when a sanitized href is later rendered or followed. "javascript:" is the
// obvious one, but "data:" and "vbscript:" are equally executable in a browser
// context, so all three are neutralized.
var unsafeHrefSchemes = []string{"javascript:", "data:", "vbscript:"}

func sanitizeJSHref(n *html.Node) {
	for i := range n.Attr {
		if n.Attr[i].Key != "href" {
			continue
		}
		if hasUnsafeScheme(n.Attr[i].Val) {
			n.Attr[i].Val = "#"
		}
	}
}

// hasUnsafeScheme reports whether href uses one of the unsafe schemes. The
// value is lowercased and stripped of the leading whitespace and control
// characters browsers ignore when resolving a scheme, so "\njava\tscript:" style
// evasions do not slip past the prefix check.
func hasUnsafeScheme(href string) bool {
	cleaned := strings.Map(func(r rune) rune {
		if r <= 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, href)
	cleaned = strings.ToLower(cleaned)
	for _, scheme := range unsafeHrefSchemes {
		if strings.HasPrefix(cleaned, scheme) {
			return true
		}
	}
	return false
}

// ─── Browser fetch with timeout ────────────────────────────────────────────

// fetchWithBrowser runs the browser fetch bound to ctx plus a timeout. The
// backend kills its process (group) when the context ends.
func fetchWithBrowser(ctx context.Context, b fetchBrowser, url string, timeout time.Duration) ([]byte, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	data, err := b.Fetch(ctx, url)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("browser fetch timed out after %v", timeout)
		}
		return nil, err
	}
	return data, nil
}
