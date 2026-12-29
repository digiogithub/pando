package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
)

// cookieRequestAllowed decides whether a request authenticated only by an
// ambient cookie (the frame cookie, see project_frames.go) may proceed. Plain
// reads are free; every other method and every websocket upgrade needs proof
// that the browser issued it from this very origin, so a page on another port
// or site cannot ride the cookie.
func cookieRequestAllowed(r *http.Request) bool {
	upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && !upgrade {
		return true
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		return site == "same-origin"
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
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

// stripCookie removes one cookie from a request bound for a child, keeping any
// other cookie intact.
func stripCookie(req *http.Request, name string) {
	cookies := req.Cookies()
	req.Header.Del("Cookie")
	for _, c := range cookies {
		if c.Name != name {
			req.AddCookie(c)
		}
	}
}

type projectWebProxyTarget struct {
	baseURL   string
	apiToken  string
	transport http.RoundTripper
}

func (s *Server) handleProjectWebRedirect(w http.ResponseWriter, r *http.Request) {
	target := r.URL.Path + "/"
	if rawQuery := r.URL.RawQuery; rawQuery != "" {
		target += "?" + rawQuery
	}
	http.Redirect(w, r, target, http.StatusPermanentRedirect)
}

// handleProjectWebProxy serves /api/v1/projects/{id}/web/ on the parent's own
// origin. It is the API path for header-authenticated clients (the native
// desktop shell derives a client for it); browsers load project frames from
// the frame listener instead (project_frames.go), and no cookie authenticates
// this path any more.
func (s *Server) handleProjectWebProxy(w http.ResponseWriter, r *http.Request) {
	s.serveProjectWebProxy(w, r, r.PathValue("id"), projectWebProxyOptions{
		prefix: projectWebPrefix(r.PathValue("id")),
	})
}

// projectWebProxyOptions selects which mount a proxied request came through.
type projectWebProxyOptions struct {
	// prefix is the mount the child is served under for this request.
	prefix string
	// frame is set for the frame listener: its HTML may be framed by the
	// parent origin only, and design previews are served.
	frame bool
	// parentOrigin is the WebUI origin allowed to frame the child (frame only).
	parentOrigin string
}

func (s *Server) serveProjectWebProxy(w http.ResponseWriter, r *http.Request, projectID string, opts projectWebProxyOptions) {
	target, ok := s.lookupProjectWebProxyTarget(projectID)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "project_web_not_open"})
		return
	}
	if target.transport == nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "project_web_unavailable"})
		return
	}

	prefix := opts.prefix
	pathSuffix, rawPathSuffix, valid := validateProjectWebProxyPath(r, prefix)
	if !valid {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_project_web_path"})
		return
	}

	// The framed UI must never learn the child's token: answer its token
	// exchange here with a placeholder. Its requests are authenticated by the
	// frame cookie and the proxy swaps in the real header.
	if pathSuffix == "/api/v1/token" {
		writeJSON(w, http.StatusOK, map[string]string{"token": projectWebPlaceholderToken})
		return
	}
	isPreview := pathSuffix == "/preview" || strings.HasPrefix(pathSuffix, "/preview/")
	// Design previews render project files with no sandbox. On the frame
	// origin they cannot reach the parent UI; on the parent origin they could,
	// so this mount keeps refusing them.
	if isPreview && !opts.frame {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "preview_requires_frame_origin"})
		return
	}

	baseURL, err := url.Parse(target.baseURL)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "project_web_unavailable"})
		return
	}

	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = baseURL.Scheme
			req.URL.Host = baseURL.Host
			req.Host = baseURL.Host
			req.URL.Path = singleJoiningSlash(baseURL.Path, pathSuffix)
			if rawPathSuffix != "" {
				req.URL.RawPath = singleJoiningSlash(baseURL.EscapedPath(), rawPathSuffix)
			} else {
				req.URL.RawPath = ""
			}

			query := req.URL.Query()
			query.Del("token")
			query.Del("ticket")
			req.URL.RawQuery = query.Encode()
			req.RequestURI = ""

			req.Header.Del("X-Pando-Token")
			req.Header.Del("Authorization")
			stripCookie(req, projectFrameCookieName)
			req.Header.Set("X-Pando-Token", target.apiToken)
			req.Header.Set("X-Pando-Client", "web")
		},
		Transport:     target.transport,
		FlushInterval: -1,
		ModifyResponse: func(resp *http.Response) error {
			stripProjectWebProxyResponseHeaders(resp.Header)
			if err := rewriteProjectWebLocation(resp.Header, baseURL, prefix); err != nil {
				return err
			}
			if opts.frame {
				protectProjectFrameFraming(resp.Header, opts.parentOrigin)
				if !isPreview {
					return injectProjectFrameParentOrigin(resp, opts.parentOrigin)
				}
				return nil
			}
			protectProjectWebFraming(resp.Header)
			return nil
		},
		ErrorHandler: func(rw http.ResponseWriter, req *http.Request, err error) {
			if errors.Is(err, errProjectWebBadRedirect) {
				writeJSON(rw, http.StatusBadGateway, map[string]string{"error": "project_web_bad_redirect"})
				return
			}
			if err != nil && req.Context().Err() != nil && (req.Context().Err() == context.Canceled || req.Context().Err() == context.DeadlineExceeded) {
				return
			}
			writeJSON(rw, http.StatusBadGateway, map[string]string{"error": "project_web_unavailable"})
		},
	}
	proxy.ServeHTTP(w, r)
}

func (s *Server) lookupProjectWebProxyTarget(projectID string) (projectWebProxyTarget, bool) {
	if s.projectWebProxyLookup != nil {
		baseURL, apiToken, transport, ok := s.projectWebProxyLookup(projectID)
		if !ok || strings.TrimSpace(baseURL) == "" || strings.TrimSpace(apiToken) == "" {
			return projectWebProxyTarget{}, false
		}
		return projectWebProxyTarget{baseURL: baseURL, apiToken: apiToken, transport: transport}, true
	}
	mgr := s.projectManagerAPI()
	if mgr == nil {
		return projectWebProxyTarget{}, false
	}
	baseURL, apiToken, transport, ok := mgr.WebProxyTarget(projectID)
	if !ok {
		return projectWebProxyTarget{}, false
	}
	return projectWebProxyTarget{
		baseURL:   baseURL,
		apiToken:  apiToken,
		transport: transport,
	}, true
}

func projectWebPrefix(projectID string) string {
	return "/api/v1/projects/" + projectID + "/web"
}

func validateProjectWebProxyPath(r *http.Request, prefix string) (pathSuffix, rawPathSuffix string, ok bool) {
	pathSuffix = strings.TrimPrefix(r.URL.Path, prefix)
	rawPathSuffix = strings.TrimPrefix(projectWebRawPath(r), prefix)
	if pathSuffix == "" {
		pathSuffix = "/"
	}
	if rawPathSuffix == "" {
		rawPathSuffix = "/"
	}

	if !validateProjectWebDecodedPath(pathSuffix) {
		return "", "", false
	}
	if !validateProjectWebRawPath(rawPathSuffix) {
		return "", "", false
	}
	return pathSuffix, rawPathSuffix, true
}

func projectWebRawPath(r *http.Request) string {
	requestURI := r.RequestURI
	if idx := strings.IndexByte(requestURI, '?'); idx >= 0 {
		return requestURI[:idx]
	}
	if requestURI != "" {
		return requestURI
	}
	return r.URL.EscapedPath()
}

func validateProjectWebDecodedPath(pathSuffix string) bool {
	for _, segment := range strings.Split(strings.TrimPrefix(pathSuffix, "/"), "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

func validateProjectWebRawPath(rawPathSuffix string) bool {
	for _, rawSegment := range strings.Split(strings.TrimPrefix(rawPathSuffix, "/"), "/") {
		if rawSegment == "" {
			continue
		}
		segment, err := url.PathUnescape(rawSegment)
		if err != nil {
			return false
		}
		if segment == "." || segment == ".." {
			return false
		}
		if strings.Contains(segment, "/") || strings.Contains(segment, `\`) {
			return false
		}
	}
	return true
}

// projectWebPlaceholderToken is what the proxy answers to the framed UI's token
// exchange. It authenticates nothing: the proxy replaces it with the real token.
const projectWebPlaceholderToken = "proxied"

var errProjectWebBadRedirect = errors.New("project web: redirect leaves the project child")

// rewriteProjectWebLocation maps a redirect that points inside the child onto
// the parent's prefix and rejects one that points anywhere else.
func rewriteProjectWebLocation(headers http.Header, baseURL *url.URL, prefix string) error {
	loc := headers.Get("Location")
	if loc == "" {
		return nil
	}
	u, err := url.Parse(loc)
	if err != nil {
		return errProjectWebBadRedirect
	}
	if u.Scheme != "" || u.Host != "" {
		if !strings.EqualFold(u.Scheme, baseURL.Scheme) || !strings.EqualFold(u.Host, baseURL.Host) {
			return errProjectWebBadRedirect
		}
	} else if strings.HasPrefix(loc, "//") {
		return errProjectWebBadRedirect
	}
	if u.Scheme == "" && u.Host == "" && !strings.HasPrefix(u.Path, "/") {
		// Relative to the current document: the browser resolves it under the
		// prefix already.
		return nil
	}
	path := u.EscapedPath()
	if path == prefix || strings.HasPrefix(path, prefix+"/") {
		path = strings.TrimPrefix(path, prefix)
	}
	out := prefix + path
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.EscapedFragment()
	}
	headers.Set("Location", out)
	return nil
}

func isHTMLResponse(headers http.Header) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(headers.Get("Content-Type"))), "text/html")
}

// protectProjectWebFraming keeps HTML proxied on the parent origin from being
// framed by another origin.
func protectProjectWebFraming(headers http.Header) {
	if !isHTMLResponse(headers) {
		return
	}
	setFrameAncestors(headers, "frame-ancestors 'self'")
	headers.Set("X-Frame-Options", "SAMEORIGIN")
}

// protectProjectFrameFraming lets frame-origin HTML be embedded only by the
// parent WebUI that minted the frame session (and by the frame origin itself,
// for a design preview nested in the child UI). X-Frame-Options cannot name
// another origin, so it is dropped in favour of the CSP directive.
func protectProjectFrameFraming(headers http.Header, parentOrigin string) {
	headers.Del("X-Frame-Options")
	if !isHTMLResponse(headers) {
		return
	}
	directive := "frame-ancestors 'self'"
	if parentOrigin != "" && !strings.ContainsAny(parentOrigin, " ;,'\"\r\n") {
		directive += " " + parentOrigin
	}
	setFrameAncestors(headers, directive)
}

// setFrameAncestors replaces any frame-ancestors directive of the response's
// CSP with directive, keeping the rest of the policy.
func setFrameAncestors(headers http.Header, directive string) {
	values := headers.Values("Content-Security-Policy")
	if len(values) == 0 {
		headers.Set("Content-Security-Policy", directive)
	} else {
		merged := make([]string, 0, len(values))
		for _, value := range values {
			parts := strings.Split(value, ";")
			kept := parts[:0]
			for _, part := range parts {
				name, _, _ := strings.Cut(strings.TrimSpace(part), " ")
				if strings.EqualFold(name, "frame-ancestors") || strings.TrimSpace(part) == "" {
					continue
				}
				kept = append(kept, strings.TrimSpace(part))
			}
			merged = append(merged, strings.Join(append(kept, directive), "; "))
		}
		headers["Content-Security-Policy"] = merged
	}
}

// maxFrameInjectBytes bounds the HTML document the frame proxy rewrites; the
// child's index.html is a few KiB.
const maxFrameInjectBytes = 4 << 20

// injectProjectFrameParentOrigin tells the child UI which origin its parent
// WebUI has, so its postMessage bridge can check event.origin and address the
// parent explicitly. Only uncompressed HTML documents are touched (the child
// serves its prefixed index.html uncompressed).
func injectProjectFrameParentOrigin(resp *http.Response, parentOrigin string) error {
	if parentOrigin == "" || resp.StatusCode != http.StatusOK || !isHTMLResponse(resp.Header) ||
		resp.Header.Get("Content-Encoding") != "" || resp.Body == nil || resp.Request == nil || resp.Request.Method == http.MethodHead {
		return nil
	}
	orig := resp.Body
	body, err := io.ReadAll(io.LimitReader(orig, maxFrameInjectBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxFrameInjectBytes || !bytes.Contains(body, []byte("<head>")) {
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), orig), orig}
		return nil
	}
	_ = orig.Close()
	script := []byte("<script>window.__PANDO_PARENT_ORIGIN__=" + mustMarshalRuntimeString(parentOrigin) + ";</script>")
	body = bytes.Replace(body, []byte("<head>"), append([]byte("<head>"), script...), 1)
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

func stripProjectWebProxyResponseHeaders(headers http.Header) {
	for name := range headers {
		if strings.HasPrefix(http.CanonicalHeaderKey(name), "Access-Control-") {
			headers.Del(name)
		}
	}
	headers.Del("X-Pando-Token")
	headers.Del("Authorization")
	headers.Del("Set-Cookie")
}

func singleJoiningSlash(a, b string) string {
	switch {
	case strings.HasSuffix(a, "/") && strings.HasPrefix(b, "/"):
		return a + b[1:]
	case !strings.HasSuffix(a, "/") && !strings.HasPrefix(b, "/"):
		return a + "/" + b
	default:
		return a + b
	}
}
