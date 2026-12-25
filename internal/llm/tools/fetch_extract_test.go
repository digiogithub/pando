package tools

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const articlePage = `<!doctype html><html><head><title>Configuring the widget server in five steps</title>
<script>var tracking = "SCRIPTTEXT";</script></head>
<body>
<div id="cookie-banner" class="cookie-consent gdpr popup">We use cookies COOKIETEXT. <button>Accept</button></div>
<header class="site-header"><a href="/">SiteLogo</a><nav class="menu"><a href="/docs">NAVDOCS</a> <a href="/blog">NAVBLOG</a> <a href="/pricing">NAVPRICING</a></nav></header>
<aside class="sidebar"><h3>Related</h3><ul><li><a href="/a">SIDEBARLINK one</a></li><li><a href="/b">SIDEBARLINK two</a></li></ul></aside>
<article>
<h1>Configuring the widget server in five steps</h1>
<p>The widget server reads its configuration from a single YAML file at startup. This guide walks through every section of that file, explains the defaults and shows the commands used to validate a configuration before deploying it to production.</p>
<p>First, create the listener block. The listener decides which address and port the server binds to, whether TLS is enabled and which certificate files are loaded. A missing certificate is a fatal error at startup, so validate paths early.</p>
<pre><code>widget-server validate --config ./widget.yaml</code></pre>
<p>Second, configure the storage backend. Widgets are persisted in SQLite by default, but PostgreSQL is supported for multi-node deployments. The connection string accepts the usual libpq parameters and a pool size, which defaults to ten connections.</p>
<p>Finally, restart the service and watch the logs for the readiness message. The server reports the loaded configuration hash so operators can confirm the expected file was used.</p>
</article>
<footer class="site-footer">FOOTERTEXT Copyright 2026 Widget Corp. <a href="/privacy">Privacy</a></footer>
</body></html>`

const tinyPage = `<html><head><title>Hi</title></head><body><nav>TINYNAV</nav><p>Just a short note.</p></body></html>`

func htmlServer(t *testing.T, page string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(page))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchExtractsMainContent(t *testing.T) {
	srv := htmlServer(t, articlePage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	for _, f := range []string{"markdown", "text", "auto"} {
		resp, err := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL + "/" + f, Format: f})
		if err != nil || resp.IsError {
			t.Fatalf("%s: err=%v resp=%q", f, err, resp.Content)
		}
		for _, want := range []string{"Configuring the widget server", "single YAML file", "widget-server validate --config ./widget.yaml", "readiness message"} {
			if !strings.Contains(resp.Content, want) {
				t.Errorf("%s: missing %q in %q", f, want, resp.Content)
			}
		}
		for _, bad := range []string{"NAVDOCS", "NAVPRICING", "FOOTERTEXT", "SIDEBARLINK", "COOKIETEXT", "SCRIPTTEXT"} {
			if strings.Contains(resp.Content, bad) {
				t.Errorf("%s: extracted content should not contain %q:\n%s", f, bad, resp.Content)
			}
		}
	}
}

func TestFetchRawModeKeepsFullPage(t *testing.T) {
	srv := htmlServer(t, articlePage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	resp, err := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Raw: true})
	if err != nil || resp.IsError {
		t.Fatalf("err=%v resp=%q", err, resp.Content)
	}
	for _, want := range []string{"single YAML file", "SIDEBARLINK", "COOKIETEXT"} {
		if !strings.Contains(resp.Content, want) {
			t.Errorf("raw mode: missing %q in %q", want, resp.Content)
		}
	}
	if strings.Contains(resp.Content, "SCRIPTTEXT") {
		t.Errorf("raw mode must still strip scripts")
	}
}

func TestFetchTinyPageFallsBackToFullPage(t *testing.T) {
	srv := htmlServer(t, tinyPage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	resp, err := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Browser: "http"})
	if err != nil || resp.IsError {
		t.Fatalf("err=%v resp=%q", err, resp.Content)
	}
	if !strings.Contains(resp.Content, "Just a short note.") {
		t.Errorf("tiny page content lost: %q", resp.Content)
	}
	if _, ok := extractMainContent([]byte(tinyPage), srv.URL); ok {
		t.Errorf("extraction should report a miss for a tiny page")
	}
}

func TestFetchHTMLFormatIsUnmodified(t *testing.T) {
	srv := htmlServer(t, articlePage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "html", MaxLength: -1})
	if resp.Content != articlePage {
		t.Errorf("html format must return the page as served")
	}
}

func TestFetchCacheKeySeparatesExtractionMode(t *testing.T) {
	var hits atomic.Int32
	srv := htmlServer(t, articlePage, &hits)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	ctx := context.Background()

	main1, _ := runFetch(t, tool, ctx, FetchParams{URL: srv.URL, Format: "markdown"})
	raw1, _ := runFetch(t, tool, ctx, FetchParams{URL: srv.URL, Format: "markdown", Raw: true})
	if hits.Load() != 2 {
		t.Fatalf("raw and extracted fetches must not share a cache entry: hits=%d", hits.Load())
	}
	if main1.Content == raw1.Content {
		t.Fatalf("raw and extracted output should differ")
	}
	main2, _ := runFetch(t, tool, ctx, FetchParams{URL: srv.URL, Format: "markdown"})
	raw2, _ := runFetch(t, tool, ctx, FetchParams{URL: srv.URL, Format: "markdown", Raw: true})
	// A prompt reuses the cached content of its extraction mode.
	tool.promptRunner = func(context.Context, string, string) (string, error) { return "ok", nil }
	runFetch(t, tool, ctx, FetchParams{URL: srv.URL, Format: "markdown", Prompt: "q"})
	if hits.Load() != 2 {
		t.Errorf("repeat fetches should be cache hits: hits=%d", hits.Load())
	}
	if main1.Content != main2.Content || raw1.Content != raw2.Content {
		t.Errorf("cached results differ from the originals")
	}
	if fetchCacheKey("u", "markdown", "auto", "main") == fetchCacheKey("u", "markdown", "auto", "raw") {
		t.Errorf("cache key must include the extraction mode")
	}
}

func TestFetchPromptUsesRunner(t *testing.T) {
	srv := htmlServer(t, articlePage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	var gotPrompt, gotContent string
	tool.promptRunner = func(_ context.Context, prompt, content string) (string, error) {
		gotPrompt, gotContent = prompt, content
		return "  The default pool size is ten connections.  ", nil
	}
	resp, err := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Prompt: "What is the default pool size?"})
	if err != nil || resp.IsError {
		t.Fatalf("err=%v resp=%q", err, resp.Content)
	}
	if gotPrompt != "What is the default pool size?" {
		t.Errorf("prompt not forwarded: %q", gotPrompt)
	}
	if !strings.Contains(gotContent, "pool size") || strings.Contains(gotContent, "NAVDOCS") {
		t.Errorf("runner should get the extracted Markdown, got %q", gotContent)
	}
	want := "URL: " + srv.URL + "\n\nThe default pool size is ten connections."
	if resp.Content != want {
		t.Errorf("got %q, want %q", resp.Content, want)
	}
}

func TestFetchPromptAnswerIsCapped(t *testing.T) {
	srv := htmlServer(t, articlePage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	tool.promptRunner = func(context.Context, string, string) (string, error) {
		return strings.Repeat("a", fetchPromptMaxAnswer+500), nil
	}
	resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Prompt: "q"})
	if !strings.Contains(resp.Content, "[answer truncated]") || len(resp.Content) > fetchPromptMaxAnswer+200 {
		t.Errorf("answer not capped: len=%d", len(resp.Content))
	}
	resp, _ = runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Prompt: "q", MaxLength: 100})
	if !strings.Contains(resp.Content, "content truncated at 100 chars") {
		t.Errorf("max_length must apply to the answer: %q", resp.Content)
	}
}

func TestFetchPromptWithoutModelReturnsContent(t *testing.T) {
	prev := fetchPromptRunner.Load()
	SetFetchPromptRunner(nil)
	t.Cleanup(func() { fetchPromptRunner.Store(prev) })

	srv := htmlServer(t, articlePage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	resp, err := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Prompt: "q"})
	if err != nil || resp.IsError {
		t.Fatalf("err=%v resp=%q", err, resp.Content)
	}
	if !strings.HasPrefix(resp.Content, "[prompt ignored: no fetch or summarizer model configured.") || !strings.Contains(resp.Content, "single YAML file") {
		t.Errorf("expected note + content, got %q", resp.Content)
	}

	tool.promptRunner = func(context.Context, string, string) (string, error) {
		return "", errors.New("upstream 500")
	}
	resp, _ = runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Prompt: "q"})
	if !strings.HasPrefix(resp.Content, "[prompt failed: upstream 500.") || !strings.Contains(resp.Content, "single YAML file") {
		t.Errorf("runner failure should fall back to content, got %q", resp.Content)
	}
}

func TestFetchPromptUsesRegisteredRunner(t *testing.T) {
	prev := fetchPromptRunner.Load()
	SetFetchPromptRunner(func(context.Context, string, string) (string, error) { return "global answer", nil })
	t.Cleanup(func() { fetchPromptRunner.Store(prev) })

	srv := htmlServer(t, articlePage, nil)
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown", Prompt: "q"})
	if !strings.HasSuffix(resp.Content, "global answer") {
		t.Errorf("registered runner not used: %q", resp.Content)
	}
}
