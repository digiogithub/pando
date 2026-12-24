package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/permission"
)

type fakeFetchBrowser struct {
	calls atomic.Int32
	fn    func(ctx context.Context, url string) ([]byte, error)
}

func (f *fakeFetchBrowser) Name() string { return "fake" }
func (f *fakeFetchBrowser) Fetch(ctx context.Context, url string) ([]byte, error) {
	f.calls.Add(1)
	if f.fn != nil {
		return f.fn(ctx, url)
	}
	return []byte("<html><body><h1>rendered by browser</h1></body></html>"), nil
}

func newTestFetchTool(t *testing.T, fb *fakeFetchBrowser) *fetchTool {
	t.Helper()
	prev := config.Get()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir()})
	t.Cleanup(func() { config.SetForTests(prev) })
	perms := newAnsweringPermissions(t, func(svc permission.Service, req permission.PermissionRequest) { svc.Grant(req) })
	tool := NewFetchTool(perms).(*fetchTool)
	tool.newBrowser = func(name string) (fetchBrowser, error) { return fb, nil }
	return tool
}

func runFetch(t *testing.T, tool *fetchTool, ctx context.Context, p FetchParams) (ToolResponse, error) {
	t.Helper()
	ctx = context.WithValue(ctx, SessionIDContextKey, "s1")
	ctx = context.WithValue(ctx, MessageIDContextKey, "m1")
	in, _ := json.Marshal(p)
	return tool.Run(ctx, ToolCall{ID: "c", Name: FetchToolName, Input: string(in)})
}

func TestFetchJSONPassthrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"a":1,"b":[1,2]}`))
	}))
	defer srv.Close()
	fb := &fakeFetchBrowser{}
	tool := newTestFetchTool(t, fb)
	for _, f := range []string{"json", "auto", "markdown"} {
		resp, err := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL + "/" + f, Format: f})
		if err != nil || resp.IsError {
			t.Fatalf("%s: err=%v resp=%v", f, err, resp.Content)
		}
		if !strings.Contains(resp.Content, `"a": 1`) {
			t.Errorf("%s: JSON not pretty printed: %q", f, resp.Content)
		}
	}
	if fb.calls.Load() != 0 {
		t.Errorf("browser must not run for JSON")
	}
}

func TestFetchPlainTextRaw(t *testing.T) {
	const body = "# Title\n\nline <b>two</b>\n  indented\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte(body))
	}))
	defer srv.Close()
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	for _, f := range []string{"text", "markdown", "auto", "html"} {
		resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL + "/" + f, Format: f})
		if resp.Content != body {
			t.Errorf("%s: want raw body, got %q", f, resp.Content)
		}
	}
}

func TestFetchBinaryNotDumped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00binary"))
	}))
	defer srv.Close()
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "auto"})
	if !strings.Contains(resp.Content, "Binary content not shown") || strings.Contains(resp.Content, "PNG") {
		t.Errorf("unexpected: %q", resp.Content)
	}
}

const codePage = `<!doctype html><html><head><title>t</title><script>var x = 1;</script><style>p{}</style></head>
<body><header><h1>Page Title</h1><nav><a href="/x">NAVLINK</a></nav></header>
<main><p>Intro paragraph that is reasonably long so the page is not an empty shell, with enough words to count as real static content for the heuristic.</p>
<p>More explanatory text about configuration and fonts goes right here, again to keep the visible text well above the shell threshold used.</p>
<pre><code>loadConfig(content="abc")
font="Arial"
window.x = 1;
var y = 2;</code></pre></main><footer>FOOTERTEXT</footer></body></html>`

func TestFetchHTMLPreservesCodeAndHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(codePage))
	}))
	defer srv.Close()
	fb := &fakeFetchBrowser{}
	tool := newTestFetchTool(t, fb)
	// Raw (full-page) mode keeps the page header; main-content extraction is
	// covered in fetch_extract_test.go.
	for _, f := range []string{"text", "markdown"} {
		resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL + "/" + f, Format: f, Raw: true})
		for _, want := range []string{`loadConfig(content="abc")`, `font="Arial"`, "window.x = 1;", "var y = 2;", "Page Title"} {
			if !strings.Contains(resp.Content, want) {
				t.Errorf("%s: missing %q in %q", f, want, resp.Content)
			}
		}
		for _, bad := range []string{"NAVLINK", "FOOTERTEXT", "var x = 1"} {
			if strings.Contains(resp.Content, bad) {
				t.Errorf("%s: should not contain %q", f, bad)
			}
		}
	}
	if fb.calls.Load() != 0 {
		t.Errorf("auto mode launched a browser for static HTML")
	}
}

func TestCleanHTMLContentDirect(t *testing.T) {
	out := string(cleanHTMLContent([]byte(`<body><a onclick="x()" href="javascript:evil()">l</a><p style="c:d">json="v"</p></body>`), defaultHTMLCleaningOptions()))
	if strings.Contains(out, "onclick") || strings.Contains(out, "javascript:") || strings.Contains(out, "style=") {
		t.Errorf("attrs not sanitized: %s", out)
	}
	if !strings.Contains(out, "json=&#34;v&#34;") && !strings.Contains(out, `json="v"`) {
		t.Errorf("text corrupted: %s", out)
	}
}

func TestFetchAutoFallsBackToBrowserForSPA(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<html><body><div id="root"></div><script src="/app.js"></script></body></html>`))
	}))
	defer srv.Close()
	fb := &fakeFetchBrowser{}
	tool := newTestFetchTool(t, fb)
	resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "text"})
	if fb.calls.Load() != 1 || !strings.Contains(resp.Content, "rendered by browser") {
		t.Errorf("calls=%d content=%q", fb.calls.Load(), resp.Content)
	}
}

func TestFetchAutoFallsBackOn403(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "blocked", http.StatusForbidden)
	}))
	defer srv.Close()
	fb := &fakeFetchBrowser{}
	tool := newTestFetchTool(t, fb)
	resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "text"})
	if fb.calls.Load() != 1 || !strings.Contains(resp.Content, "rendered by browser") {
		t.Errorf("calls=%d content=%q", fb.calls.Load(), resp.Content)
	}
}

func TestFetchHTTPErrorShowsExcerpt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nothing here", http.StatusNotFound)
	}))
	defer srv.Close()
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "text"})
	if !resp.IsError || !strings.Contains(resp.Content, "404") || !strings.Contains(resp.Content, "nothing here") {
		t.Errorf("got %+v", resp)
	}
}

func TestFetchExplicitBrowserForced(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(codePage))
	}))
	defer srv.Close()
	fb := &fakeFetchBrowser{}
	tool := newTestFetchTool(t, fb)
	runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "text", Browser: "chrome"})
	if fb.calls.Load() != 1 {
		t.Errorf("explicit browser not used")
	}
}

func TestFetchCancellationStopsBrowser(t *testing.T) {
	done := make(chan struct{})
	fb := &fakeFetchBrowser{fn: func(ctx context.Context, url string) ([]byte, error) {
		<-ctx.Done()
		close(done)
		return nil, ctx.Err()
	}}
	tool := newTestFetchTool(t, fb)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start := time.Now()
	runFetch(t, tool, ctx, FetchParams{URL: "http://example.invalid", Format: "text", Browser: "chrome", Timeout: 60})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("browser runner not cancelled")
	}
	if time.Since(start) > 2*time.Second {
		t.Error("fetch did not return promptly after cancel")
	}
}

func TestFetchTimeoutKillsBrowser(t *testing.T) {
	fb := &fakeFetchBrowser{fn: func(ctx context.Context, url string) ([]byte, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	_, err := fetchWithBrowser(context.Background(), fb, "http://x", 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err=%v", err)
	}
}

func TestFetchCacheHit(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		w.Write([]byte("hello"))
	}))
	defer srv.Close()
	tool := newTestFetchTool(t, &fakeFetchBrowser{})
	now := time.Now()
	tool.cache.now = func() time.Time { return now }
	for i := 0; i < 2; i++ {
		resp, _ := runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "text"})
		if resp.Content != "hello" {
			t.Fatalf("content %q", resp.Content)
		}
	}
	if hits.Load() != 1 {
		t.Errorf("expected 1 upstream hit, got %d", hits.Load())
	}
	// different format -> miss
	runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "markdown"})
	if hits.Load() != 2 {
		t.Errorf("format must be part of key, hits=%d", hits.Load())
	}
	// expiry
	now = now.Add(16 * time.Minute)
	runFetch(t, tool, context.Background(), FetchParams{URL: srv.URL, Format: "text"})
	if hits.Load() != 3 {
		t.Errorf("cache should expire, hits=%d", hits.Load())
	}
}
