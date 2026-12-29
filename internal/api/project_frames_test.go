package api

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/sandbox/portguard"
)

// startTestFrames gives s a running frame listener on loopback and returns its
// port. The listener is closed when the test ends.
func startTestFrames(t *testing.T, s *Server) int {
	t.Helper()
	restore := portguard.SetSharedDirForTests(t.TempDir())
	t.Cleanup(restore)
	frames, err := newProjectFrames()
	if err != nil {
		t.Fatalf("newProjectFrames: %v", err)
	}
	s.frames = frames
	if s.bindHost == "" {
		s.bindHost = "127.0.0.1"
	}
	if err := s.startFrameListener("127.0.0.1"); err != nil {
		t.Fatalf("startFrameListener: %v", err)
	}
	t.Cleanup(s.closeFrameListener)
	port := s.frames.Port()
	if port == 0 {
		t.Fatal("frame listener reports no port")
	}
	return port
}

// frameTestEnv is a parent (main API over httptest) with a running frame
// listener in front of a fake TLS child.
type frameTestEnv struct {
	s         *Server
	parent    *httptest.Server
	child     *httptest.Server
	framePort int
	childHits atomic.Int32
}

func newFrameTestEnv(t *testing.T, childHandler http.HandlerFunc) *frameTestEnv {
	t.Helper()
	env := &frameTestEnv{}
	env.child = newChildTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.childHits.Add(1)
		childHandler(w, r)
	}))
	env.s, env.parent = newProjectsWebServer(t, func(projectID string) (string, string, http.RoundTripper, bool) {
		if projectID != "p1" && projectID != "p2" {
			return "", "", nil, false
		}
		return env.child.URL, "child-token", env.child.Client().Transport, true
	})
	env.framePort = startTestFrames(t, env.s)
	return env
}

func (e *frameTestEnv) frameURL(path string) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", e.framePort, path)
}

// mintTicket asks the parent API for a frame URL the way the WebUI does.
func (e *frameTestEnv) mintTicket(t *testing.T, projectID string) (webURL, frameOrigin string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.parent.URL+"/api/v1/projects/"+projectID+"/web/ticket", strings.NewReader("{}"))
	req.Header.Set("X-Pando-Token", "parent-token")
	resp, err := e.parent.Client().Do(req)
	if err != nil {
		t.Fatalf("ticket: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ticket status = %d body=%s", resp.StatusCode, readAllString(t, resp.Body))
	}
	var out struct {
		WebURL      string `json:"web_url"`
		FrameOrigin string `json:"frame_origin"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out.WebURL, out.FrameOrigin
}

func noRedirectClient(jar http.CookieJar) *http.Client {
	return &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func frameGet(t *testing.T, client *http.Client, rawURL string) (*http.Response, string) {
	t.Helper()
	resp, err := client.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	body := readAllString(t, resp.Body)
	resp.Body.Close()
	return resp, body
}

// exchange redeems a ticket URL and returns a client holding the frame cookie.
func (e *frameTestEnv) exchange(t *testing.T, webURL string) (*http.Client, *http.Cookie) {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	client := noRedirectClient(jar)
	resp, _ := frameGet(t, client, webURL)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("exchange status = %d, want 303", resp.StatusCode)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("exchange set %d cookies, want 1", len(cookies))
	}
	return client, cookies[0]
}

func TestProjectFrameTicketExchangeSetsScopedCookieAndCleansURL(t *testing.T) {
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	webURL, frameOrigin := env.mintTicket(t, "p1")
	if frameOrigin != env.frameURL("") {
		t.Fatalf("frame_origin = %q, want %q", frameOrigin, env.frameURL(""))
	}
	if !strings.HasPrefix(webURL, env.frameURL("/p/p1/?ticket=")) {
		t.Fatalf("web_url = %q", webURL)
	}
	if strings.Contains(webURL, "parent-token") || strings.Contains(webURL, "child-token") {
		t.Fatalf("web_url leaks a token: %q", webURL)
	}

	jar, _ := cookiejar.New(nil)
	client := noRedirectClient(jar)
	resp, _ := frameGet(t, client, webURL+"&x=1")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/p/p1/?x=1" {
		t.Fatalf("Location = %q, want the clean URL /p/p1/?x=1", loc)
	}
	c := resp.Cookies()[0]
	if c.Name != projectFrameCookieName || c.Path != "/p/p1/" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie = %+v", c)
	}
	if strings.Contains(c.Value, "parent-token") || strings.Contains(c.Value, "child-token") {
		t.Fatal("frame cookie carries a token")
	}

	// The cookie now authenticates the frame.
	resp, _ = frameGet(t, client, env.frameURL("/p/p1/assets/app.js"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticated frame GET = %d", resp.StatusCode)
	}
}

func TestProjectFrameTicketsAreSingleUseExpiringAndProjectBound(t *testing.T) {
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	t.Run("reuse", func(t *testing.T) {
		webURL, _ := env.mintTicket(t, "p1")
		env.exchange(t, webURL)
		// A second browser (no cookie) replaying the ticket is refused.
		resp, body := frameGet(t, noRedirectClient(nil), webURL)
		if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "invalid_frame_ticket") {
			t.Fatalf("reuse = %d %q, want 401 invalid_frame_ticket", resp.StatusCode, body)
		}
	})

	t.Run("wrong project", func(t *testing.T) {
		webURL, _ := env.mintTicket(t, "p1")
		wrong := strings.Replace(webURL, "/p/p1/", "/p/p2/", 1)
		resp, _ := frameGet(t, noRedirectClient(nil), wrong)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("wrong project = %d, want 401", resp.StatusCode)
		}
		// The attempt burnt the ticket: it no longer works for p1 either.
		resp, _ = frameGet(t, noRedirectClient(nil), webURL)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("ticket after wrong-project attempt = %d, want 401", resp.StatusCode)
		}
	})

	t.Run("expired", func(t *testing.T) {
		now := time.Now()
		env.s.frames.now = func() time.Time { return now }
		t.Cleanup(func() { env.s.frames.now = time.Now })
		webURL, _ := env.mintTicket(t, "p1")
		now = now.Add(frameTicketTTL + time.Second)
		resp, _ := frameGet(t, noRedirectClient(nil), webURL)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expired = %d, want 401", resp.StatusCode)
		}
	})

	t.Run("unknown", func(t *testing.T) {
		resp, _ := frameGet(t, noRedirectClient(nil), env.frameURL("/p/p1/?ticket=deadbeef"))
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unknown ticket = %d, want 401", resp.StatusCode)
		}
	})

	t.Run("spent ticket with a live session just redirects", func(t *testing.T) {
		webURL, _ := env.mintTicket(t, "p1")
		client, _ := env.exchange(t, webURL)
		resp, _ := frameGet(t, client, webURL)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/p/p1/" {
			t.Fatalf("reload with spent ticket = %d %q", resp.StatusCode, resp.Header.Get("Location"))
		}
	})

	if hits := env.childHits.Load(); hits != 0 {
		t.Fatalf("ticket requests reached the child %d times", hits)
	}
}

func TestProjectFrameRequiresSessionAndBindsCookieToProject(t *testing.T) {
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	resp, body := frameGet(t, noRedirectClient(nil), env.frameURL("/p/p1/"))
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "unauthorized") {
		t.Fatalf("no session = %d %q", resp.StatusCode, body)
	}

	// The parent API token is not a frame credential.
	req, _ := http.NewRequest(http.MethodGet, env.frameURL("/p/p1/?token=parent-token"), nil)
	req.Header.Set("X-Pando-Token", "parent-token")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("parent token on the frame origin = %d, want 401", r2.StatusCode)
	}

	// A p1 cookie replayed against p2 is refused.
	webURL, _ := env.mintTicket(t, "p1")
	_, cookie := env.exchange(t, webURL)
	req, _ = http.NewRequest(http.MethodGet, env.frameURL("/p/p2/"), nil)
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	r3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	r3.Body.Close()
	if r3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("p1 cookie on p2 = %d, want 401", r3.StatusCode)
	}

	// Unknown routes and odd ids are not served.
	for _, path := range []string{"/", "/api/v1/sessions", "/p/a%2Fb/", "/api/v1/token"} {
		resp, _ := frameGet(t, noRedirectClient(nil), env.frameURL(path))
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s = %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestProjectFrameProxyNeverExposesTokensOrCookie(t *testing.T) {
	var sawCookie, sawToken atomic.Value
	sawCookie.Store("")
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(projectFrameCookieName); err == nil {
			sawCookie.Store(c.Value)
		}
		sawToken.Store(r.Header.Get("X-Pando-Token"))
		w.Header().Set("X-Pando-Token", "child-token")
		w.Header().Add("Set-Cookie", "evil=1; Path=/")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	webURL, _ := env.mintTicket(t, "p1")
	client, _ := env.exchange(t, webURL)

	resp, body := frameGet(t, client, env.frameURL("/p/p1/api/v1/sessions?token=proxied"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if sawCookie.Load().(string) != "" {
		t.Fatal("the child saw the frame cookie")
	}
	if sawToken.Load() != "child-token" {
		t.Fatalf("child token header = %v", sawToken.Load())
	}
	if resp.Header.Get("X-Pando-Token") != "" || len(resp.Header.Values("Set-Cookie")) != 0 {
		t.Fatal("child token or cookie leaked to the frame origin")
	}
	if strings.Contains(body, "child-token") {
		t.Fatal("child token in the body")
	}

	// The framed UI's token exchange gets the placeholder.
	resp, body = frameGet(t, client, env.frameURL("/p/p1/api/v1/token"))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"proxied"`) {
		t.Fatalf("token exchange = %d %q", resp.StatusCode, body)
	}
}

func TestProjectFrameCookieOnlyWritesNeedSameOrigin(t *testing.T) {
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	webURL, _ := env.mintTicket(t, "p1")
	_, cookie := env.exchange(t, webURL)
	host := fmt.Sprintf("127.0.0.1:%d", env.framePort)
	parentHost := strings.TrimPrefix(env.parent.URL, "http://")

	cases := []struct {
		name, method string
		headers      map[string]string
		wantStatus   int
	}{
		{"GET no proof", http.MethodGet, nil, http.StatusOK},
		{"POST no proof", http.MethodPost, nil, http.StatusForbidden},
		{"POST same-origin fetch metadata", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-origin"}, http.StatusOK},
		{"POST same-site (the parent) fetch metadata", http.MethodPost, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"POST frame Origin", http.MethodPost, map[string]string{"Origin": "http://" + host}, http.StatusOK},
		{"POST parent Origin", http.MethodPost, map[string]string{"Origin": "http://" + parentHost}, http.StatusForbidden},
		{"WS upgrade no proof", http.MethodGet, map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(tc.method, env.frameURL("/p/p1/api/v1/x"), nil)
			req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
		})
	}
}

func TestProjectFrameWebSocketPTY(t *testing.T) {
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		mt, msg, err := conn.ReadMessage()
		if err == nil {
			_ = conn.WriteMessage(mt, msg)
		}
	})
	webURL, _ := env.mintTicket(t, "p1")
	_, cookie := env.exchange(t, webURL)

	header := http.Header{}
	header.Set("Origin", env.frameURL(""))
	header.Set("Cookie", cookie.Name+"="+cookie.Value)
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/p/p1/api/v1/terminal/pty", env.framePort), header)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, []byte("hi")); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, msg, err := conn.ReadMessage()
	if err != nil || string(msg) != "hi" {
		t.Fatalf("echo = %q, %v", msg, err)
	}
}

func TestProjectFrameServesPreviewAndFramesOnlyForParent(t *testing.T) {
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>x</title></head><body>` + r.URL.Path + `</body></html>`))
	})

	// Mint through the API as the WebUI does, from the parent origin.
	req, _ := http.NewRequest(http.MethodPost, env.parent.URL+"/api/v1/projects/p1/web/ticket", nil)
	req.Header.Set("X-Pando-Token", "parent-token")
	req.Header.Set("Origin", env.parent.URL)
	resp, err := env.parent.Client().Do(req)
	if err != nil {
		t.Fatalf("ticket: %v", err)
	}
	var minted struct {
		WebURL string `json:"web_url"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&minted)
	resp.Body.Close()
	client, _ := env.exchange(t, minted.WebURL)

	page, body := frameGet(t, client, env.frameURL("/p/p1/"))
	if page.StatusCode != http.StatusOK {
		t.Fatalf("index = %d", page.StatusCode)
	}
	wantCSP := "default-src 'self'; frame-ancestors 'self' " + env.parent.URL
	if csp := page.Header.Get("Content-Security-Policy"); csp != wantCSP {
		t.Fatalf("CSP = %q, want %q", csp, wantCSP)
	}
	if page.Header.Get("X-Frame-Options") != "" {
		t.Fatal("X-Frame-Options would block the cross-origin parent")
	}
	injected := `<head><script>window.__PANDO_PARENT_ORIGIN__="` + env.parent.URL + `";</script>`
	if !strings.Contains(body, injected) {
		t.Fatalf("parent origin not injected: %q", body)
	}

	preview, body := frameGet(t, client, env.frameURL("/p/p1/preview/tok/index.html?bridge=1"))
	if preview.StatusCode != http.StatusOK || !strings.Contains(body, "/preview/tok/index.html") {
		t.Fatalf("preview = %d %q", preview.StatusCode, body)
	}
	if strings.Contains(body, "__PANDO_PARENT_ORIGIN__") {
		t.Fatal("preview documents must not be rewritten")
	}
	if strings.Contains(body, "not_available_in_project_tab") {
		t.Fatal("preview still refused")
	}
}

func TestProjectWebParentOriginNoLongerAcceptsCookies(t *testing.T) {
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	webURL, _ := env.mintTicket(t, "p1")
	_, cookie := env.exchange(t, webURL)

	for _, c := range []*http.Cookie{
		{Name: cookie.Name, Value: cookie.Value},
		{Name: "pando_project_web", Value: "anything"},
	} {
		req, _ := http.NewRequest(http.MethodGet, env.parent.URL+"/api/v1/projects/p1/web/", nil)
		req.AddCookie(c)
		resp, err := env.parent.Client().Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("cookie %s on the parent origin = %d, want 401", c.Name, resp.StatusCode)
		}
	}
	// The open/list endpoints no longer set a cookie on the parent origin.
	req, _ := http.NewRequest(http.MethodGet, env.parent.URL+"/api/v1/projects/web", nil)
	req.Header.Set("X-Pando-Token", "parent-token")
	resp, err := env.parent.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()
	if len(resp.Cookies()) != 0 {
		t.Fatalf("list set cookies on the parent origin: %v", resp.Cookies())
	}
}

func TestCORSDeniesFrameOrigin(t *testing.T) {
	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	frameOrigin := env.frameURL("")

	for _, method := range []string{http.MethodOptions, http.MethodGet, http.MethodPost} {
		req, _ := http.NewRequest(method, env.parent.URL+"/api/v1/sessions", nil)
		req.Header.Set("Origin", frameOrigin)
		req.Header.Set("Access-Control-Request-Method", "GET")
		req.Header.Set("Access-Control-Request-Headers", "x-pando-token")
		resp, err := env.parent.Client().Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		body := readAllString(t, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "frame_origin_forbidden") {
			t.Fatalf("%s from frame origin = %d %q", method, resp.StatusCode, body)
		}
		if resp.Header.Get("Access-Control-Allow-Origin") != "" || resp.Header.Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("%s from frame origin got CORS headers %v", method, resp.Header)
		}
	}

	// Another host name on the frame port is the frame origin too.
	req, _ := http.NewRequest(http.MethodGet, env.parent.URL+"/api/v1/sessions", nil)
	req.Header.Set("Origin", fmt.Sprintf("http://localhost:%d", env.framePort))
	resp, err := env.parent.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("localhost frame origin = %d, want 403", resp.StatusCode)
	}

	// Other origins keep the existing behaviour (no credentials ever allowed).
	req, _ = http.NewRequest(http.MethodOptions, env.parent.URL+"/api/v1/sessions", nil)
	req.Header.Set("Origin", "http://127.0.0.1:5173")
	resp, err = env.parent.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	resp.Body.Close()
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" || resp.Header.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("dev origin CORS = %v", resp.Header)
	}
}

func TestProjectFrameBasicAuthAndExternalAccess(t *testing.T) {
	prev := config.Get()
	config.SetForTests(&config.Config{Server: config.APIServerConfig{
		Enabled: true,
		BasicAuth: config.BasicAuthConfig{
			Enabled: true,
			Users:   []config.BasicAuthUser{{Username: "u", Password: "p"}},
		},
	}})
	t.Cleanup(func() { config.SetForTests(prev) })

	env := newFrameTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	// Pretend the external-access toggle moved the server off loopback.
	env.s.bindMu.Lock()
	env.s.bindHost = "0.0.0.0"
	env.s.bindMu.Unlock()

	resp, body := frameGet(t, noRedirectClient(nil), env.frameURL("/p/p1/"))
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "basic_auth_required") {
		t.Fatalf("exposed frame without session = %d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("WWW-Authenticate") != "" {
		t.Fatal("frame must not raise a native credential prompt")
	}

	// Basic credentials alone open no frame: the session is minted through the
	// parent API.
	req, _ := http.NewRequest(http.MethodGet, env.frameURL("/p/p1/"), nil)
	req.SetBasicAuth("u", "p")
	r2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	r2.Body.Close()
	if r2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("basic auth alone = %d, want 401", r2.StatusCode)
	}

	// Minting needs basic auth (or the token) on the parent API.
	req, _ = http.NewRequest(http.MethodPost, env.parent.URL+"/api/v1/projects/p1/web/ticket", nil)
	r3, err := env.parent.Client().Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	r3.Body.Close()
	if r3.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous ticket mint = %d, want 401", r3.StatusCode)
	}

	webURL, _ := env.mintTicket(t, "p1")
	client, _ := env.exchange(t, webURL)
	resp, _ = frameGet(t, client, env.frameURL("/p/p1/"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("exposed frame with session = %d", resp.StatusCode)
	}
}

func TestProjectFrameListenerLifecycle(t *testing.T) {
	restore := portguard.SetSharedDirForTests(t.TempDir())
	t.Cleanup(restore)

	mainPort := freePort(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	frames, err := newProjectFrames()
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{
		config:      ServerConfig{Host: "127.0.0.1", Port: mainPort, StartupMode: "app"},
		token:       "test-token",
		frames:      frames,
		bindHost:    "127.0.0.1",
		initialHost: "127.0.0.1",
		rebindCh:    make(chan net.Listener, 1),
		httpServer:  &http.Server{Handler: mux},
	}
	done := make(chan error, 1)
	go func() { done <- s.Start() }()
	waitHealthy(t, mainPort)

	port := s.frames.Port()
	if port == 0 {
		t.Fatal("Start did not open the frame listener")
	}
	frameHealthy := func() bool {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusNoContent
	}
	registered := func() bool {
		for _, owner := range portguard.LocalOwners()[port] {
			if owner == frameListenerOwner {
				return true
			}
		}
		return false
	}
	if !frameHealthy() || !registered() {
		t.Fatalf("frame listener healthy=%v registered=%v", frameHealthy(), registered())
	}

	// External access on and off: the frame port follows and keeps its number.
	for _, host := range []string{"0.0.0.0", "127.0.0.1"} {
		if err := s.Rebind(host); err != nil {
			t.Fatalf("Rebind(%s): %v", host, err)
		}
		waitHealthy(t, mainPort)
		if got := s.frames.Port(); got != port {
			t.Fatalf("frame port after rebind to %s = %d, want %d", host, got, port)
		}
		if !frameHealthy() || !registered() {
			t.Fatalf("after rebind to %s: healthy=%v registered=%v", host, frameHealthy(), registered())
		}
	}

	// Shutdown releases the port and its portguard registration.
	s.closeFrameListener()
	if registered() {
		t.Fatal("frame port still registered in portguard after shutdown")
	}
	if frameHealthy() {
		t.Fatal("frame listener still answering after shutdown")
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatalf("frame port not released: %v", err)
	}
	ln.Close()

	_ = s.httpServer.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not exit")
	}
}

func TestProjectFramesDisabledInChildMode(t *testing.T) {
	frames, _ := newProjectFrames()
	s := &Server{config: ServerConfig{StartupMode: "project-child"}, frames: frames}
	if err := s.startFrameListener("127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	if s.frames.Port() != 0 {
		t.Fatal("a project child must not open a frame listener")
	}
}

func TestRequestOriginPrefersOriginHeader(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8765/api/v1/projects/p1/web/open", nil)
	if got := requestOrigin(r); got != "http://127.0.0.1:8765" {
		t.Fatalf("no Origin = %q", got)
	}
	r.Header.Set("Origin", "http://localhost:5173")
	if got := requestOrigin(r); got != "http://localhost:5173" {
		t.Fatalf("Origin = %q", got)
	}
	r.Header.Set("Origin", "javascript:alert(1)")
	if got := requestOrigin(r); got != "http://127.0.0.1:8765" {
		t.Fatalf("bad Origin = %q", got)
	}
}
