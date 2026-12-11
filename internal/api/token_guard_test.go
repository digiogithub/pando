package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

// ALCH-T-0117: the API token endpoint and the browser.
//
// On a loopback bind /api/v1/token hands out the credential that opens every
// other route with no credential of its own. A browser is a process on this
// machine that runs code from anywhere, so the endpoint must not answer a
// cross-site request or a DNS-rebound one, and must not be cross-origin
// readable. These drive the real middleware stack, because the wildcard CORS
// header and the guard live in different layers and only the pair is the fix.

// tokenGuardStack builds the middleware stack in front of the token handler and
// one other API route.
func tokenGuardStack(s *Server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/token", s.handleToken)
	mux.HandleFunc("/api/v1/project", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"ok": "true"})
	})
	return s.corsMiddleware(s.basicAuthMiddleware(s.authMiddleware(mux)))
}

// tokenRequestFor is what a browser or a client sends: Host and any headers.
func tokenRequestFor(host string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/token", nil)
	req.Host = host
	req.RemoteAddr = "127.0.0.1:50000"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLoopbackTokenIsHandedToTheWebUIAndToNonBrowserClients(t *testing.T) {
	s := withBasicAuth(t, "127.0.0.1", false)
	h := tokenGuardStack(s)

	for name, req := range map[string]*http.Request{
		"a native client with no browser headers": tokenRequestFor("127.0.0.1:8765", nil),
		"the Web UI from its own origin": tokenRequestFor("127.0.0.1:8765", map[string]string{
			"Origin": "http://127.0.0.1:8765", "Sec-Fetch-Site": "same-origin",
		}),
		"localhost":                tokenRequestFor("localhost:8765", nil),
		"an IPv6 loopback address": tokenRequestFor("[::1]:8765", nil),
		"a name under .localhost":  tokenRequestFor("pando.localhost:8765", nil),
		"a typed address":          tokenRequestFor("127.0.0.1:8765", map[string]string{"Sec-Fetch-Site": "none"}),
	} {
		rec := serve(h, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), s.token) {
			t.Errorf("%s: status %d, body %q; want the token", name, rec.Code, rec.Body.String())
		}
	}
}

func TestACrossOriginPageCannotGetTheToken(t *testing.T) {
	s := withBasicAuth(t, "127.0.0.1", false)
	h := tokenGuardStack(s)

	for name, headers := range map[string]map[string]string{
		"a page on another site":           {"Origin": "https://evil.example"},
		"a page on another loopback port":  {"Origin": "http://localhost:3000"},
		"the right host on the wrong port": {"Origin": "http://127.0.0.1:9"},
		"the right host over https":        {"Origin": "https://127.0.0.1:8765"},
		"an opaque origin":                 {"Origin": "null"},
		"a cross-site fetch":               {"Sec-Fetch-Site": "cross-site"},
		"a same-site fetch":                {"Sec-Fetch-Site": "same-site"},
	} {
		rec := serve(h, tokenRequestFor("127.0.0.1:8765", headers))
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), s.token) {
			t.Errorf("%s: status %d, body %q; want a refusal that does not carry the token", name, rec.Code, rec.Body.String())
		}
	}
}

func TestADNSReboundPageCannotGetTheToken(t *testing.T) {
	// To the browser the page and the server are one origin, so Origin and
	// Sec-Fetch-Site both look same-origin. Only the Host header, which carries
	// the attacker's name, tells it apart.
	s := withBasicAuth(t, "127.0.0.1", false)
	h := tokenGuardStack(s)

	rec := serve(h, tokenRequestFor("attacker.example:8765", map[string]string{
		"Origin": "http://attacker.example:8765", "Sec-Fetch-Site": "same-origin",
	}))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "host_not_allowed") {
		t.Fatalf("status %d, body %q; want host_not_allowed", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), s.token) {
		t.Fatal("the token was handed to a rebound page")
	}
}

func TestTheTokenIsNeverCrossOriginReadable(t *testing.T) {
	s := withBasicAuth(t, "127.0.0.1", false)
	h := tokenGuardStack(s)

	rec := serve(h, tokenRequestFor("127.0.0.1:8765", nil))
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("the token response carries Access-Control-Allow-Origin %q", got)
	}

	// A preflight gets no permission either.
	pre := httptest.NewRequest(http.MethodOptions, "/api/v1/token", nil)
	pre.Host = "127.0.0.1:8765"
	pre.Header.Set("Origin", "https://evil.example")
	pre.Header.Set("Access-Control-Request-Method", "POST")
	if got := serve(h, pre).Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("the preflight carries Access-Control-Allow-Origin %q", got)
	}

	// Everything else keeps the behaviour it had: those routes need the token,
	// which a hostile page can no longer obtain.
	other := httptest.NewRequest(http.MethodGet, "/api/v1/project", nil)
	other.Host = "127.0.0.1:8765"
	other.Header.Set("X-Pando-Token", s.token)
	if got := serve(h, other).Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("another API route's CORS header changed to %q", got)
	}
}

func TestAnExposedServerKeepsBasicAuthAndRefusesACrossOriginPageEvenWithCredentials(t *testing.T) {
	s := withBasicAuth(t, "0.0.0.0", true, config.BasicAuthUser{Username: "admin", Password: "secret"})
	h := tokenGuardStack(s)

	// The browser attaches basic-auth credentials by itself once the person has
	// logged in, so a cross-site page rides them. The origin rule applies here too.
	req := tokenRequestFor("pando.corp.example:8765", map[string]string{"Origin": "https://evil.example"})
	req.RemoteAddr = "192.168.1.20:5000"
	req.SetBasicAuth("admin", "secret")
	if rec := serve(h, req); rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), s.token) {
		t.Fatalf("cross-origin with credentials: status %d, body %q", rec.Code, rec.Body.String())
	}

	// The host rule is about a loopback bind only: an exposed server has real
	// host names, and the same request from its own origin works.
	req = tokenRequestFor("pando.corp.example:8765", map[string]string{"Origin": "http://pando.corp.example:8765"})
	req.RemoteAddr = "192.168.1.20:5000"
	req.SetBasicAuth("admin", "secret")
	if rec := serve(h, req); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), s.token) {
		t.Fatalf("same-origin with credentials: status %d, body %q", rec.Code, rec.Body.String())
	}
}
