package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestBrowserGuard: a page on another site can send a POST without a preflight,
// and /mcp would start an agent with it.
func TestBrowserGuard(t *testing.T) {
	const local, remote = "127.0.0.1:9767", "192.0.2.1:9767"
	for _, tc := range []struct {
		name, addr, token, host string
		headers                 map[string]string
		want                    int
	}{
		{"plain client", local, "", local, nil, 200},
		{"client by name", local, "", "localhost:9767", nil, 200},
		{"own page", local, "", local, map[string]string{"Origin": "http://" + local, "Sec-Fetch-Site": "same-origin"}, 200},
		{"allowed origin", local, "", local, map[string]string{"Origin": "https://ok.example", "Sec-Fetch-Site": "cross-site"}, 200},
		{"other site", local, "", local, map[string]string{"Origin": "https://evil.example", "Content-Type": "text/plain"}, 403},
		{"other site, opaque origin", local, "", local, map[string]string{"Origin": "null"}, 403},
		{"other site, no origin", local, "", local, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"other local port", local, "", local, map[string]string{"Origin": "http://127.0.0.1:3000", "Sec-Fetch-Site": "same-site"}, 403},
		{"rebound domain", local, "", "evil.example:9767", map[string]string{"Origin": "http://evil.example:9767"}, 403},
		{"exposed listener keeps its names", remote, "", "box.example:9767", nil, 200},
		{"exposed listener, rebound domain", "0.0.0.0:9767", "", "evil.example:9767", map[string]string{"Origin": "http://evil.example:9767"}, 403},
		{"exposed listener, own page by address", "0.0.0.0:9767", "", remote, map[string]string{"Origin": "http://" + remote}, 200},
		{"container to host", local, "", "host.docker.internal:9767", nil, 200},
		{"IPv6 loopback", "[::1]:9767", "", "[::1]:9767", map[string]string{"Origin": "http://[::1]:9767"}, 200},
		{"own page behind TLS", local, "t", "box.example", map[string]string{"Authorization": "Bearer t", "Origin": "https://box.example"}, 200},
		{"token, proxied name", local, "t", "box.example", map[string]string{"Authorization": "Bearer t"}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(Config{Addr: tc.addr, Token: tc.token, AllowedOrigins: []string{"https://ok.example"}})
			r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
			r.Host = tc.host
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			s.httpServer.Handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d: %.120s", w.Code, tc.want, w.Body)
			}
		})
	}
}

func TestBrowserGuardReads(t *testing.T) {
	s := New(Config{Addr: "127.0.0.1:9767"})
	get := func(path, host string, h map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Host = host
		for k, v := range h {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(w, r)
		return w
	}
	link := get("/ui", "127.0.0.1:9767", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"})
	if link.Code != 200 || link.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("link to the UI: %d, X-Frame-Options %q", link.Code, link.Header().Get("X-Frame-Options"))
	}
	for _, path := range []string{"/health", "/ui"} {
		if w := get(path, "evil.example:9767", nil); w.Code != 403 {
			t.Errorf("rebound page read %s: %d", path, w.Code)
		}
	}
}
