package api

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// The API token endpoint and the browser (ALCH-T-0117).
//
// /api/v1/token hands a caller the credential every other /api/ route wants, and
// on a loopback bind it does so with no credential of its own: the server is
// reachable only from this machine, and the Web UI needs a token before it can
// make a single call. That trust is about *processes on this machine*. A browser
// is a process on this machine that runs code from anywhere, and two things let a
// hostile page use it:
//
//   - Cross-origin reads. The CORS layer answered every non-AG-UI route with
//     `Access-Control-Allow-Origin: *`, so a page on any origin could POST to
//     http://127.0.0.1:<port>/api/v1/token and read the token back.
//   - DNS rebinding. A page on attacker.example whose name later resolves to
//     127.0.0.1 is, to the browser, same-origin with the server, so no CORS rule
//     applies at all. The only thing that still tells the request apart is the
//     Host header, which carries the attacker's name.
//
// The token opens every route, tools and terminals included, so both are closed
// here, in front of the token only: the Web UI asks for it from its own origin,
// and a native client sends neither header.
//
// What this does not do. Another user of the same machine can still connect to a
// loopback port and ask: nothing about a TCP connection says which user made it.
// A shared host needs [Server.BasicAuth] (which gates this endpoint once the
// server is exposed) or a server not shared with other users.

// tokenRequestBrowserSafe reports whether a request for the API token may be
// answered, and when it may not, the error code to give.
//
// Rules, in order:
//
//  1. A browser says where a request came from. `Sec-Fetch-Site` of anything but
//     same-origin or none (a typed address) is a cross-site request.
//  2. An `Origin` header, which browsers send on every cross-origin request and on
//     every POST, must be this server's own origin.
//  3. On a loopback bind the `Host` header must name this machine. A rebound page
//     carries its own name there. This rule is skipped for a server that is bound
//     to a real interface: it has legitimate host names of its own, and it is
//     behind basic auth by then.
//
// A request with none of these headers (curl, the native UI, tests) passes: it
// is not a browser, so there is no ambient authority to abuse.
func (s *Server) tokenRequestBrowserSafe(r *http.Request) (bool, string) {
	if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site != "" {
		if !strings.EqualFold(site, "same-origin") && !strings.EqualFold(site, "none") {
			return false, "cross_origin_forbidden"
		}
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		if !sameOriginAsRequest(origin, r) {
			return false, "cross_origin_forbidden"
		}
	}
	if isLoopbackHost(s.BindHost()) && !hostNamesThisMachine(r.Host) {
		return false, "host_not_allowed"
	}
	return true, ""
}

// sameOriginAsRequest reports whether origin (an Origin header) is the origin
// this request was made to: same scheme, same host and port.
func sameOriginAsRequest(origin string, r *http.Request) bool {
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Host == "" {
		return false
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return strings.EqualFold(parsed.Scheme, scheme) && strings.EqualFold(parsed.Host, r.Host)
}

// hostNamesThisMachine reports whether a Host header (with or without a port)
// names the loopback interface: localhost, a loopback address, or a name under
// .localhost, which resolves to loopback by specification (RFC 6761).
func hostNamesThisMachine(hostHeader string) bool {
	host := strings.TrimSpace(hostHeader)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	if isLoopbackHost(host) {
		return true
	}
	return strings.HasSuffix(strings.ToLower(host), ".localhost")
}
