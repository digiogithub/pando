package server

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// browserGuard refuses requests that a web page of another site makes. CORS is
// not enough: it hides the answer from the page, but a "simple" POST still runs,
// and a tools/call here starts agents on this machine.
//
// A request is refused when Sec-Fetch-Site or Origin says it comes from another
// site, unless that origin is in the allow-list. Without a token, Host is checked
// too, because a page can rebind its own domain to this address (see hostAllowed).
// Clients that are not browsers send neither header and pass.
//
// No page may frame the task UI either: a click in a hidden frame would count as
// the user's own.
func (s *Server) browserGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		origin := r.Header.Get("Origin")
		switch {
		case s.isAllowedOrigin(origin):
			next.ServeHTTP(w, r)
		case s.token == "" && !s.hostAllowed(r):
			http.Error(w, "host not allowed", http.StatusForbidden)
		// The liveness probe changes nothing and another site cannot read it.
		case r.URL.Path != "/health" && crossSite(r, origin):
			http.Error(w, "origin not allowed", http.StatusForbidden)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func crossSite(r *http.Request, origin string) bool {
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return true
		}
	}
	// A link the user follows to the task UI is a cross-site GET navigation; it
	// changes nothing and the other page cannot read it.
	if r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Mode") == "navigate" {
		return false
	}
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	return site != "" && site != "same-origin" && site != "none"
}

// hostAllowed reports whether Host is a name that no other site can own. On a
// loopback listener every request must use one. A listener exposed on purpose
// has names of its own, so there only a browser's request is held to it: its
// pages must open the UI by address. A rebound page's plain GET carries nothing
// that marks it as a browser's and is not caught on an exposed listener.
func (s *Server) hostAllowed(r *http.Request) bool {
	host := hostOnly(r.Host)
	// Docker forwards this name to the host's loopback.
	if namesLoopback(host) || host == "host.docker.internal" {
		return true
	}
	if namesLoopback(hostOnly(s.addr)) {
		return false
	}
	browser := r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != ""
	return !browser || net.ParseIP(host) != nil
}

func hostOnly(hostport string) string {
	host := strings.TrimSpace(hostport)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	return strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
}

// namesLoopback reports whether a bare host is this machine's loopback.
func namesLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
