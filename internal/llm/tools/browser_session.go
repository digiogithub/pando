package tools

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/digiogithub/pando/internal/browser"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/sandbox/portguard"
	uiautobrowser "github.com/digiogithub/pando/internal/uiauto/platform/browser"
)

// Bounds of the per-session console and network buffers. Older entries are
// dropped (and counted) once a buffer is full, so a chatty page cannot grow
// memory without limit between two reads by the model.
const (
	browserConsoleBufferSize = 500
	browserNetworkBufferSize = 500
)

// browserSession holds a chromedp allocator + browser context for one pando session.
type browserSession struct {
	allocCtx    context.Context
	allocCancel context.CancelFunc
	ctx         context.Context
	ctxCancel   context.CancelFunc
	lastUsed    time.Time
	// tempDir is a throw-away profile Pando created for this session; it is
	// removed on close. Never set for the persistent isolated profile or a
	// user-supplied/system profile.
	tempDir string
	// profileDir is the persistent profile directory claimed by this session
	// (see claimBrowserProfile); released, never deleted, on close.
	profileDir string
	// For remote browsers (e.g. Lightpanda, Obscura), the managed server process.
	serverProcess *exec.Cmd
	// unguard releases the DevTools port from the sandbox's guarded-port
	// registry (a sandboxed command reaching CDP could drive the browser).
	unguard func()
	// jsDriven is true when the browser engine behind this session does not
	// support chromedp's high-level query actions (WaitVisible, Click,
	// SendKeys, OuterHTML, Text, selector Screenshot) and must be driven via
	// plain JavaScript instead. See browserNeedsJSDriver in
	// browser_jsdriven.go for why.
	jsDriven bool
	// Console and network event buffers (used by devtools tools), bounded.
	consoleLogs ringBuffer[BrowserConsoleEntry]
	networkLog  ringBuffer[BrowserNetworkEntry]
	// snap holds the latest accessibility snapshot refs (browser_snapshot.go).
	snap *browserSnapshotStore
	mu   sync.Mutex
}

// ringBuffer keeps the newest max entries and counts the ones it dropped.
// Not safe for concurrent use: callers hold browserSession.mu.
type ringBuffer[T any] struct {
	max     int
	items   []T
	dropped int
}

func newRingBuffer[T any](max int) ringBuffer[T] {
	return ringBuffer[T]{max: max}
}

func (r *ringBuffer[T]) push(item T) {
	limit := r.max
	if limit <= 0 {
		limit = browserConsoleBufferSize
	}
	if len(r.items) >= limit {
		// Shift in place: buffers are small, and this keeps items in order
		// for the in-place status updates of the network log.
		copy(r.items, r.items[1:])
		r.items = r.items[:len(r.items)-1]
		r.dropped++
	}
	r.items = append(r.items, item)
}

// snapshot copies the buffered items and the dropped counter; clear resets
// both afterwards.
func (r *ringBuffer[T]) snapshot(clear bool) ([]T, int) {
	out := make([]T, len(r.items))
	copy(out, r.items)
	dropped := r.dropped
	if clear {
		r.items = r.items[:0]
		r.dropped = 0
	}
	return out, dropped
}

// BrowserConsoleEntry holds a single JS console message captured during a browser session.
type BrowserConsoleEntry struct {
	Level   string
	Message string
	Time    time.Time
}

// BrowserNetworkEntry holds metadata for a single network request captured during a browser session.
type BrowserNetworkEntry struct {
	RequestID string
	URL       string
	Method    string
	Status    int
	MimeType  string
	Time      time.Time
}

type browserNetworkUpdate struct {
	Status   int
	MimeType string
}

// browserStart is an in-flight browser launch for one pando session. Other
// callers for the same session wait on done; callers for other sessions are
// never blocked by it.
type browserStart struct {
	done   chan struct{}
	sess   *browserSession
	err    error
	closed bool // set by Close* while the launch was running
}

type browserRegistry struct {
	mu       sync.Mutex
	sessions map[string]*browserSession
	starting map[string]*browserStart
	// approvedOrigins records, per pando session, the origins the user
	// allowed browser_navigate to open (see browser_permissions.go).
	approvedOrigins map[string]map[string]bool
	cfg             *config.InternalToolsConfig
	// live reads the configuration in effect each time, instead of cfg.
	live bool
}

// settings returns the browser settings. Callers hold mu.
func (r *browserRegistry) settings() *config.InternalToolsConfig {
	if r.live {
		if c := config.Get(); c != nil {
			return &c.InternalTools
		}
	}
	return r.cfg
}

var globalBrowserRegistry = &browserRegistry{
	sessions:        make(map[string]*browserSession),
	starting:        make(map[string]*browserStart),
	approvedOrigins: make(map[string]map[string]bool),
}

// InitBrowserRegistry sets the config for the global browser registry. Without
// one it follows the configuration in effect, reloads included.
// Must be called at app startup when BrowserEnabled=true.
func InitBrowserRegistry(cfg *config.InternalToolsConfig) {
	globalBrowserRegistry.mu.Lock()
	defer globalBrowserRegistry.mu.Unlock()
	globalBrowserRegistry.cfg = cfg
	globalBrowserRegistry.live = cfg == nil
}

// launchBrowser starts a browser for a pando session. A package variable so
// tests can replace it with a fake that needs no real browser.
var launchBrowser = launchBrowserSession

// GetOrCreateBrowserSession returns the existing browser session for the given
// pando sessionID, or creates a new one if it doesn't exist.
//
// The registry lock is only held to look up or reserve the session, never
// while a browser starts (which can take seconds): concurrent callers for the
// same session wait for that one launch, callers for other sessions proceed.
func GetOrCreateBrowserSession(sessionID string) (*browserSession, error) {
	reg := globalBrowserRegistry
	reg.mu.Lock()
	if sess, ok := reg.sessions[sessionID]; ok {
		sess.lastUsed = time.Now()
		reg.mu.Unlock()
		// Re-publish on every reuse too: harmless, and keeps the CDP
		// uiauto backend (Phase 6) pointed at the freshest chromedp
		// context for this session even if it was rebuilt elsewhere.
		uiautobrowser.RegisterSession(sessionID, sess.ctx)
		return sess, nil
	}
	if st, ok := reg.starting[sessionID]; ok {
		reg.mu.Unlock()
		<-st.done
		return st.sess, st.err
	}

	cfg := reg.settings()
	if cfg == nil {
		reg.mu.Unlock()
		return nil, fmt.Errorf("browser registry not initialized")
	}

	// Enforce max sessions limit (launches in flight count too).
	if len(reg.sessions)+len(reg.starting) >= cfg.BrowserMaxSessions {
		reg.mu.Unlock()
		return nil, fmt.Errorf("max browser sessions (%d) reached; close existing sessions first", cfg.BrowserMaxSessions)
	}
	st := &browserStart{done: make(chan struct{})}
	reg.starting[sessionID] = st
	reg.mu.Unlock()

	sess, err := launchBrowser(sessionID, cfg)

	reg.mu.Lock()
	delete(reg.starting, sessionID)
	if err == nil && st.closed {
		err = fmt.Errorf("browser session %s was closed while starting", sessionID)
		reg.mu.Unlock()
		sess.shutdown()
		sess = nil
	} else {
		if err == nil {
			sess.lastUsed = time.Now()
			reg.sessions[sessionID] = sess
		}
		reg.mu.Unlock()
	}
	st.sess, st.err = sess, err
	close(st.done)
	if err != nil {
		return nil, err
	}

	// Publish this session's chromedp context to the CDP uiauto backend
	// (Phase 6, internal/uiauto/platform/browser) so desktop_* tools can
	// serve accessibility data from it without launching a second browser.
	// This is a one-way push (tools -> uiauto/platform/browser): this
	// package already imports internal/uiauto (desktop_common.go), and
	// platform/browser never imports back into internal/llm/tools, so
	// there is no import cycle.
	uiautobrowser.RegisterSession(sessionID, sess.ctx)
	return sess, nil
}

// launchBrowserSession resolves the configured browser, picks its profile
// and starts it. It runs without the registry lock.
func launchBrowserSession(sessionID string, cfg *config.InternalToolsConfig) (*browserSession, error) {
	resolvedInstall, ok := ResolveBrowserInstall(cfg.BrowserType, cfg.BrowserExecutable)
	if !ok {
		return nil, fmt.Errorf("browser %q is not installed or browser executable is invalid", cfg.BrowserType)
	}

	// The DevTools port is chosen here, not by the browser, so it can be
	// guarded: a sandboxed command connecting to CDP could drive the
	// browser (downloads, file:// reads) outside the sandbox.
	debugPort, err := findFreePort()
	if err != nil {
		return nil, fmt.Errorf("find free port: %w", err)
	}
	unguard := portguard.Register(debugPort, "browser-cdp")

	sess := &browserSession{
		unguard:     unguard,
		jsDriven:    browserNeedsJSDriver(resolvedInstall.Type),
		consoleLogs: newRingBuffer[BrowserConsoleEntry](browserConsoleBufferSize),
		networkLog:  newRingBuffer[BrowserNetworkEntry](browserNetworkBufferSize),
	}
	fail := func(err error) (*browserSession, error) {
		sess.shutdown()
		return nil, err
	}

	if IsRemoteBrowserType(resolvedInstall.Type) {
		// Lightpanda, Obscura, and other CDP-server browsers: launch the server
		// process and connect via remote allocator — no profile or headless
		// flags apply.
		ctx, ctxCancel, allocCtx, allocCancel, serverProcess, err := startRemoteBrowserProcess(resolvedInstall, debugPort)
		if err != nil {
			return fail(fmt.Errorf("%s startup failed: %w", resolvedInstall.Label, err))
		}
		sess.ctx, sess.ctxCancel, sess.allocCtx, sess.allocCancel, sess.serverProcess = ctx, ctxCancel, allocCtx, allocCancel, serverProcess
	} else {
		plan := planBrowserProfile(cfg, resolvedInstall, config.BrowserProfileDir())
		if plan.Warning != "" {
			logging.Warn(plan.Warning, "dir", strings.TrimSpace(cfg.BrowserUserDataDir))
		}
		useTemp := plan.UserDataDir == ""
		if !useTemp && !claimBrowserProfile(plan.UserDataDir, sessionID) {
			// Another pando session already drives this profile: a second
			// browser on the same user-data-dir would hand off to the first
			// one (Chromium's process singleton), so use a throw-away one.
			useTemp = true
		}
		if !useTemp {
			sess.profileDir = plan.UserDataDir
			if plan.Isolated {
				if err := os.MkdirAll(plan.UserDataDir, 0o700); err != nil {
					return fail(fmt.Errorf("create browser profile dir: %w", err))
				}
			}
			ctx, ctxCancel, allocCtx, allocCancel, err := startBrowserProcess(resolvedInstall.Executable, cfg.BrowserHeadless, plan.UserDataDir, plan.ProfileDir, debugPort)
			if err == nil {
				sess.ctx, sess.ctxCancel, sess.allocCtx, sess.allocCancel = ctx, ctxCancel, allocCtx, allocCancel
			} else if isBrowserProfileLockError(err) {
				// Profile held by a browser outside Pando: fall back below.
				releaseBrowserProfile(sess.profileDir, sessionID)
				sess.profileDir = ""
				useTemp = true
			} else {
				return fail(fmt.Errorf("browser startup failed: %w", err))
			}
		}
		if useTemp {
			// startBrowserWithTempProfile owns the only deletable dir; a
			// user or isolated profile is never recorded as tempDir.
			ctx, ctxCancel, allocCtx, allocCancel, tempDir, err := startBrowserWithTempProfile(resolvedInstall.Executable, cfg.BrowserHeadless, debugPort)
			if err != nil {
				return fail(fmt.Errorf("browser profile is in use and temporary profile startup failed: %w", err))
			}
			sess.ctx, sess.ctxCancel, sess.allocCtx, sess.allocCancel, sess.tempDir = ctx, ctxCancel, allocCtx, allocCancel, tempDir
		}
	}

	// Set up event capture (console + network) for the new session.
	sess.setupConsoleCapture()
	sess.setupNetworkCapture()
	if err := chromedp.Run(sess.ctx, network.Enable()); err != nil {
		return fail(fmt.Errorf("enable network domain: %w", err))
	}
	return sess, nil
}

// browserProfilePlan is the profile a local browser is started with.
type browserProfilePlan struct {
	UserDataDir string // empty: use a throw-away temp profile
	ProfileDir  string // --profile-directory, only for the system profile
	Isolated    bool   // the persistent Pando-owned profile
	System      bool   // the user's own browser profile (opt-in)
	Warning     string // set when a configured dir was ignored
}

// planBrowserProfile decides which profile the managed browser uses:
//   - default: an isolated, persistent Pando-owned profile under
//     isolatedBase/<browser type> (never deleted on close);
//   - BrowserUserDataDir: that directory, unless it is the user's own browser
//     profile and BrowserUseSystemProfile is off (an auto-filled value);
//   - BrowserUseSystemProfile with no dir: the detected system profile.
func planBrowserProfile(cfg *config.InternalToolsConfig, install BrowserInstall, isolatedBase string) browserProfilePlan {
	isolated := browserProfilePlan{Isolated: true}
	if isolatedBase != "" {
		browserType := NormalizeBrowserType(install.Type)
		if browserType == "" {
			browserType = "chrome"
		}
		isolated.UserDataDir = filepath.Join(isolatedBase, browserType)
	} else {
		isolated.Isolated = false // temp profile
	}

	explicit := strings.TrimSpace(cfg.BrowserUserDataDir)
	if explicit != "" {
		if browser.IsSystemProfileDir(explicit) {
			if !cfg.BrowserUseSystemProfile {
				isolated.Warning = "browserUserDataDir points at your own browser profile; ignoring it and using Pando's isolated profile (set browserUseSystemProfile = true to use it)"
				return isolated
			}
			plan := browserProfilePlan{UserDataDir: explicit, System: true}
			if filepath.Clean(explicit) == filepath.Clean(install.UserDataDir) {
				plan.ProfileDir = install.ProfileDir
			}
			return plan
		}
		return browserProfilePlan{UserDataDir: explicit}
	}
	if cfg.BrowserUseSystemProfile && strings.TrimSpace(install.UserDataDir) != "" {
		return browserProfilePlan{UserDataDir: install.UserDataDir, ProfileDir: install.ProfileDir, System: true}
	}
	return isolated
}

// Persistent profile directories in use by a live (or starting) session.
var (
	browserProfilesMu    sync.Mutex
	browserProfilesInUse = map[string]string{} // clean dir -> pando session ID
)

// claimBrowserProfile marks dir as driven by sessionID. It fails when another
// session holds it.
func claimBrowserProfile(dir, sessionID string) bool {
	key := filepath.Clean(dir)
	browserProfilesMu.Lock()
	defer browserProfilesMu.Unlock()
	if owner, ok := browserProfilesInUse[key]; ok && owner != sessionID {
		return false
	}
	browserProfilesInUse[key] = sessionID
	return true
}

func releaseBrowserProfile(dir, sessionID string) {
	if dir == "" {
		return
	}
	key := filepath.Clean(dir)
	browserProfilesMu.Lock()
	defer browserProfilesMu.Unlock()
	if browserProfilesInUse[key] == sessionID {
		delete(browserProfilesInUse, key)
	}
}

// shutdown stops the browser and releases everything the session holds. It
// deletes only a temp profile Pando created (tempDir), never profileDir.
func (sess *browserSession) shutdown() {
	if sess == nil {
		return
	}
	if sess.ctxCancel != nil {
		sess.ctxCancel()
	}
	if sess.allocCancel != nil {
		sess.allocCancel()
	}
	if sess.serverProcess != nil && sess.serverProcess.Process != nil {
		_ = sess.serverProcess.Process.Kill()
	}
	if sess.unguard != nil {
		sess.unguard()
		sess.unguard = nil
	}
	if sess.profileDir != "" {
		browserProfilesMu.Lock()
		delete(browserProfilesInUse, filepath.Clean(sess.profileDir))
		browserProfilesMu.Unlock()
	}
	if sess.tempDir != "" {
		_ = os.RemoveAll(sess.tempDir)
	}
}

func isBrowserProfileLockError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "process_singleton") || strings.Contains(msg, "singletonlock") || strings.Contains(msg, "singletonsocket") || strings.Contains(msg, "profile appears to be in use") || strings.Contains(msg, "user data directory is already in use")
}

func startBrowserProcess(executable string, headless bool, userDataDir, profileDir string, debugPort int) (context.Context, context.CancelFunc, context.Context, context.CancelFunc, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(executable),
		chromedp.Flag("headless", headless),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.Flag("disable-dev-shm-usage", true),
	)
	if debugPort > 0 {
		// Overrides the default remote-debugging-port=0; chromedp still reads
		// the websocket URL from the browser's output.
		opts = append(opts, chromedp.Flag("remote-debugging-port", strconv.Itoa(debugPort)))
	}
	if userDataDir != "" {
		opts = append(opts, chromedp.UserDataDir(userDataDir))
	}
	if profileDir != "" {
		opts = append(opts, chromedp.Flag("profile-directory", profileDir))
	}

	allocCtx, allocCancel := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, ctxCancel := chromedp.NewContext(allocCtx)
	if err := chromedp.Run(ctx); err != nil {
		ctxCancel()
		allocCancel()
		return nil, nil, nil, nil, err
	}
	return ctx, ctxCancel, allocCtx, allocCancel, nil
}

func startBrowserWithTempProfile(executable string, headless bool, debugPort int) (context.Context, context.CancelFunc, context.Context, context.CancelFunc, string, error) {
	tempDir, err := os.MkdirTemp("", "pando-browser-profile-*")
	if err != nil {
		return nil, nil, nil, nil, "", err
	}
	ctx, ctxCancel, allocCtx, allocCancel, err := startBrowserProcess(executable, headless, tempDir, "", debugPort)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		return nil, nil, nil, nil, "", err
	}
	return ctx, ctxCancel, allocCtx, allocCancel, tempDir, nil
}

// CloseBrowserSession cancels and removes the browser session for the given pando sessionID.
func CloseBrowserSession(sessionID string) {
	reg := globalBrowserRegistry
	reg.mu.Lock()
	delete(reg.approvedOrigins, sessionID)
	if st, ok := reg.starting[sessionID]; ok {
		st.closed = true
	}
	sess, ok := reg.sessions[sessionID]
	if ok {
		delete(reg.sessions, sessionID)
	}
	reg.mu.Unlock()
	if !ok {
		return
	}
	uiautobrowser.UnregisterSession(sessionID)
	sess.shutdown()
}

// CloseAllBrowserSessions cancels all browser sessions. Call on app shutdown.
func CloseAllBrowserSessions() {
	reg := globalBrowserRegistry
	reg.mu.Lock()
	sessions := reg.sessions
	reg.sessions = make(map[string]*browserSession)
	reg.approvedOrigins = make(map[string]map[string]bool)
	for _, st := range reg.starting {
		st.closed = true
	}
	reg.mu.Unlock()

	for id, sess := range sessions {
		uiautobrowser.UnregisterSession(id)
		sess.shutdown()
	}
}

// setupConsoleCapture installs a chromedp event listener that captures JS console
// messages into sess.consoleLogs for later retrieval by BrowserConsoleLogsTool.
func (sess *browserSession) setupConsoleCapture() {
	chromedp.ListenTarget(sess.ctx, func(ev interface{}) {
		if msg, ok := ev.(*runtime.EventConsoleAPICalled); ok {
			var parts []string
			for _, arg := range msg.Args {
				parts = append(parts, string(arg.Value))
			}
			level := string(msg.Type)
			message := fmt.Sprintf("%s", joinStrings(parts, " "))
			entry := BrowserConsoleEntry{
				Level:   level,
				Message: message,
				Time:    time.Now(),
			}
			sess.mu.Lock()
			sess.consoleLogs.push(entry)
			sess.mu.Unlock()
		}
	})
}

// setupNetworkCapture installs a chromedp event listener that captures network
// requests into sess.networkLog for later retrieval by BrowserNetworkTool.
func (sess *browserSession) setupNetworkCapture() {
	chromedp.ListenTarget(sess.ctx, sess.handleNetworkEvent(make(map[string]browserNetworkUpdate)))
}

// maxPendingNetworkUpdates bounds responses seen before their request.
const maxPendingNetworkUpdates = browserNetworkBufferSize

// handleNetworkEvent returns the network event handler; split out so tests
// can feed it events without a browser.
func (sess *browserSession) handleNetworkEvent(updates map[string]browserNetworkUpdate) func(ev interface{}) {
	return func(ev interface{}) {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		log := sess.networkLog.items

		switch event := ev.(type) {
		case *network.EventRequestWillBeSent:
			entry := BrowserNetworkEntry{
				RequestID: string(event.RequestID),
				URL:       event.Request.URL,
				Method:    event.Request.Method,
				Time:      time.Now(),
			}
			if update, ok := updates[entry.RequestID]; ok {
				entry.Status = update.Status
				entry.MimeType = update.MimeType
				delete(updates, entry.RequestID)
			}
			sess.networkLog.push(entry)
		case *network.EventResponseReceived:
			requestID := string(event.RequestID)
			updated := false
			for i := len(log) - 1; i >= 0; i-- {
				if log[i].RequestID == requestID {
					log[i].Status = int(event.Response.Status)
					log[i].MimeType = event.Response.MimeType
					updated = true
					break
				}
			}
			if !updated && len(updates) < maxPendingNetworkUpdates {
				updates[requestID] = browserNetworkUpdate{
					Status:   int(event.Response.Status),
					MimeType: event.Response.MimeType,
				}
			}
		case *network.EventLoadingFailed:
			requestID := string(event.RequestID)
			for i := len(log) - 1; i >= 0; i-- {
				if log[i].RequestID == requestID {
					if log[i].Status == 0 {
						log[i].MimeType = event.ErrorText
					}
					break
				}
			}
		}
	}
}

// joinStrings joins string slices — avoids importing strings just for this.
func joinStrings(parts []string, sep string) string {
	result := ""
	for i, p := range parts {
		if i > 0 {
			result += sep
		}
		result += p
	}
	return result
}

// remoteBrowserServeArgs builds the "serve" argument list for a CDP-server
// browser (Lightpanda, Obscura, ...) listening on host:port.
func remoteBrowserServeArgs(browserType, host string, port int) []string {
	switch NormalizeBrowserType(browserType) {
	case "obscura":
		// Obscura defaults to blocking navigation to loopback/RFC1918
		// addresses (--allow-private-network) and to file:// URLs
		// (--allow-file-access). The server here is bound to loopback only
		// and the agent driving it already has local shell/file access, so
		// those restrictions would just break the primary use cases (local
		// dev servers on http://localhost, local file inspection) without
		// adding any real security boundary. --quiet keeps its stdout/stderr
		// out of the pando process logs.
		return []string{"serve", "--host", host, "--port", strconv.Itoa(port), "--allow-private-network", "--allow-file-access", "--quiet"}
	default: // "lightpanda" and anything else that behaves like it
		return []string{"serve", "--host", host, "--port", strconv.Itoa(port)}
	}
}

// startRemoteBrowserProcess launches a CDP-server browser (Lightpanda,
// Obscura, ...) on a free local port, waits for it to accept connections, and
// returns chromedp contexts connected via remote allocator. The returned
// *exec.Cmd must be killed when the session closes.
func startRemoteBrowserProcess(install BrowserInstall, port int) (context.Context, context.CancelFunc, context.Context, context.CancelFunc, *exec.Cmd, error) {
	if port <= 0 {
		var err error
		if port, err = findFreePort(); err != nil {
			return nil, nil, nil, nil, nil, fmt.Errorf("find free port: %w", err)
		}
	}

	host := "127.0.0.1"
	addr := fmt.Sprintf("%s:%d", host, port)
	wsURL := fmt.Sprintf("ws://%s", addr)

	args := remoteBrowserServeArgs(install.Type, host, port)
	cmd := exec.Command(install.Executable, args...) //nolint:gosec
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, nil, nil, fmt.Errorf("start %s: %w", install.Label, err)
	}

	// Wait until the CDP endpoint is reachable (up to 10 seconds).
	if err := waitForCDPEndpoint(fmt.Sprintf("http://%s/json/version", addr), 10*time.Second); err != nil {
		_ = cmd.Process.Kill()
		return nil, nil, nil, nil, nil, fmt.Errorf("%s did not become ready: %w", install.Label, err)
	}

	allocCtx, allocCancel := chromedp.NewRemoteAllocator(context.Background(), wsURL)
	ctx, ctxCancel := chromedp.NewContext(allocCtx)
	if err := chromedp.Run(ctx); err != nil {
		ctxCancel()
		allocCancel()
		_ = cmd.Process.Kill()
		return nil, nil, nil, nil, nil, fmt.Errorf("chromedp connect to %s: %w", install.Label, err)
	}

	return ctx, ctxCancel, allocCtx, allocCancel, cmd, nil
}

// findFreePort returns an available TCP port on localhost.
func findFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

// waitForCDPEndpoint polls the given HTTP URL until it returns a 200 response or
// the timeout is exceeded.
func waitForCDPEndpoint(url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 500 * time.Millisecond}
	for time.Now().Before(deadline) {
		resp, err := client.Get(url) //nolint:gosec,noctx
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timeout waiting for %s", url)
}

// getBrowserCtxWithTimeout returns a chromedp context with the configured timeout
// applied, derived from the session's browser context.
// The caller must call the returned cancel func when done.
func getBrowserCtxWithTimeout(pandoCtx context.Context, overrideSeconds ...int) (context.Context, context.CancelFunc, error) {
	sessionID, _ := GetContextValues(pandoCtx)
	if sessionID == "" {
		return nil, nil, fmt.Errorf("no session ID in context")
	}

	sess, err := GetOrCreateBrowserSession(sessionID)
	if err != nil {
		return nil, nil, err
	}

	globalBrowserRegistry.mu.Lock()
	cfg := globalBrowserRegistry.settings()
	globalBrowserRegistry.mu.Unlock()
	timeout := 30 * time.Second
	if cfg != nil {
		configuredTimeout := time.Duration(cfg.BrowserTimeout) * time.Second
		if configuredTimeout > 0 {
			timeout = configuredTimeout
		}
	}
	if len(overrideSeconds) > 0 && overrideSeconds[0] > 0 {
		timeout = time.Duration(overrideSeconds[0]) * time.Second
	}
	return mergeBrowserCtx(pandoCtx, sess.ctx, timeout)
}

// mergeBrowserCtx derives the context for one browser action from the browser
// session's context (it must stay a chromedp context) and ends it as soon as
// the tool call's context ends (Esc, run cancel, deadline) or timeout elapses.
func mergeBrowserCtx(callCtx, browserCtx context.Context, timeout time.Duration) (context.Context, context.CancelFunc, error) {
	ctx, cancel := context.WithTimeout(browserCtx, timeout)
	if callCtx == nil {
		return ctx, cancel, nil
	}
	stop := context.AfterFunc(callCtx, cancel)
	return ctx, func() { stop(); cancel() }, nil
}
