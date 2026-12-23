package tools

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/sandbox/portguard"
	uiautobrowser "github.com/digiogithub/pando/internal/uiauto/platform/browser"
)

// browserSession holds a chromedp allocator + browser context for one pando session.
type browserSession struct {
	allocCtx    context.Context
	allocCancel context.CancelFunc
	ctx         context.Context
	ctxCancel   context.CancelFunc
	lastUsed    time.Time
	tempDir     string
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
	// Console and network event buffers (used by devtools tools)
	consoleLogs []BrowserConsoleEntry
	networkLog  []BrowserNetworkEntry
	mu          sync.Mutex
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

type browserRegistry struct {
	mu       sync.Mutex
	sessions map[string]*browserSession
	cfg      *config.InternalToolsConfig
}

var globalBrowserRegistry = &browserRegistry{
	sessions: make(map[string]*browserSession),
}

// InitBrowserRegistry sets the config for the global browser registry.
// Must be called at app startup when BrowserEnabled=true.
func InitBrowserRegistry(cfg *config.InternalToolsConfig) {
	globalBrowserRegistry.mu.Lock()
	defer globalBrowserRegistry.mu.Unlock()
	globalBrowserRegistry.cfg = cfg
}

// GetOrCreateBrowserSession returns the existing browser session for the given
// pando sessionID, or creates a new one if it doesn't exist.
func GetOrCreateBrowserSession(sessionID string) (*browserSession, error) {
	globalBrowserRegistry.mu.Lock()
	defer globalBrowserRegistry.mu.Unlock()

	if sess, ok := globalBrowserRegistry.sessions[sessionID]; ok {
		sess.lastUsed = time.Now()
		// Re-publish on every reuse too: harmless, and keeps the CDP
		// uiauto backend (Phase 6) pointed at the freshest chromedp
		// context for this session even if it was rebuilt elsewhere.
		uiautobrowser.RegisterSession(sessionID, sess.ctx)
		return sess, nil
	}

	cfg := globalBrowserRegistry.cfg
	if cfg == nil {
		return nil, fmt.Errorf("browser registry not initialized")
	}

	// Enforce max sessions limit
	if len(globalBrowserRegistry.sessions) >= cfg.BrowserMaxSessions {
		return nil, fmt.Errorf("max browser sessions (%d) reached; close existing sessions first", cfg.BrowserMaxSessions)
	}

	// Build allocator options
	resolvedInstall, ok := ResolveBrowserInstall(cfg.BrowserType, cfg.BrowserExecutable)
	if !ok {
		return nil, fmt.Errorf("browser %q is not installed or browser executable is invalid", cfg.BrowserType)
	}

	var (
		ctx           context.Context
		ctxCancel     context.CancelFunc
		allocCtx      context.Context
		allocCancel   context.CancelFunc
		tempDir       string
		serverProcess *exec.Cmd
	)

	// The DevTools port is chosen here, not by the browser, so it can be
	// guarded: a sandboxed command connecting to CDP could drive the
	// browser (downloads, file:// reads) outside the sandbox.
	debugPort, err := findFreePort()
	if err != nil {
		return nil, fmt.Errorf("find free port: %w", err)
	}
	unguard := portguard.Register(debugPort, "browser-cdp")
	started := false
	defer func() {
		if !started {
			unguard()
		}
	}()

	if IsRemoteBrowserType(resolvedInstall.Type) {
		// Lightpanda, Obscura, and other CDP-server browsers: launch the server
		// process and connect via remote allocator — no profile or headless
		// flags apply.
		var err error
		ctx, ctxCancel, allocCtx, allocCancel, serverProcess, err = startRemoteBrowserProcess(resolvedInstall, debugPort)
		if err != nil {
			return nil, fmt.Errorf("%s startup failed: %w", resolvedInstall.Label, err)
		}
	} else {
		userDataDir := strings.TrimSpace(cfg.BrowserUserDataDir)
		if userDataDir == "" {
			userDataDir = resolvedInstall.UserDataDir
		}
		profileDir := strings.TrimSpace(resolvedInstall.ProfileDir)
		var err error
		// userDataDir may be the user's real profile: it is never recorded as
		// tempDir (RemoveAll'd on close). Only startBrowserWithTempProfile owns
		// a deletable dir, which is why startBrowserProcess returns no path.
		ctx, ctxCancel, allocCtx, allocCancel, err = startBrowserProcess(resolvedInstall.Executable, cfg.BrowserHeadless, userDataDir, profileDir, debugPort)
		if err != nil {
			if userDataDir != "" && isBrowserProfileLockError(err) {
				fallbackCtx, fallbackCancel, fallbackAllocCtx, fallbackAllocCancel, fallbackTempDir, fallbackErr := startBrowserWithTempProfile(resolvedInstall.Executable, cfg.BrowserHeadless, debugPort)
				if fallbackErr == nil {
					ctx = fallbackCtx
					ctxCancel = fallbackCancel
					allocCtx = fallbackAllocCtx
					allocCancel = fallbackAllocCancel
					tempDir = fallbackTempDir
				} else {
					return nil, fmt.Errorf("browser profile is already in use and temporary profile startup failed: %w", fallbackErr)
				}
			} else {
				return nil, fmt.Errorf("browser startup failed: %w", err)
			}
		}
	}

	sess := &browserSession{
		allocCtx:      allocCtx,
		allocCancel:   allocCancel,
		ctx:           ctx,
		ctxCancel:     ctxCancel,
		lastUsed:      time.Now(),
		tempDir:       tempDir,
		serverProcess: serverProcess,
		unguard:       unguard,
		jsDriven:      browserNeedsJSDriver(resolvedInstall.Type),
	}
	globalBrowserRegistry.sessions[sessionID] = sess
	started = true

	// Set up event capture (console + network) for the new session.
	sess.setupConsoleCapture()
	sess.setupNetworkCapture()
	if err := chromedp.Run(ctx, network.Enable()); err != nil {
		return nil, fmt.Errorf("enable network domain: %w", err)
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
	globalBrowserRegistry.mu.Lock()
	defer globalBrowserRegistry.mu.Unlock()

	sess, ok := globalBrowserRegistry.sessions[sessionID]
	if !ok {
		return
	}
	uiautobrowser.UnregisterSession(sessionID)
	sess.ctxCancel()
	sess.allocCancel()
	if sess.serverProcess != nil && sess.serverProcess.Process != nil {
		_ = sess.serverProcess.Process.Kill()
	}
	if sess.unguard != nil {
		sess.unguard()
	}
	if sess.tempDir != "" {
		_ = os.RemoveAll(sess.tempDir)
	}
	delete(globalBrowserRegistry.sessions, sessionID)
}

// CloseAllBrowserSessions cancels all browser sessions. Call on app shutdown.
func CloseAllBrowserSessions() {
	globalBrowserRegistry.mu.Lock()
	defer globalBrowserRegistry.mu.Unlock()

	for id, sess := range globalBrowserRegistry.sessions {
		uiautobrowser.UnregisterSession(id)
		sess.ctxCancel()
		sess.allocCancel()
		if sess.serverProcess != nil && sess.serverProcess.Process != nil {
			_ = sess.serverProcess.Process.Kill()
		}
		if sess.unguard != nil {
			sess.unguard()
		}
		if sess.tempDir != "" {
			_ = os.RemoveAll(sess.tempDir)
		}
		delete(globalBrowserRegistry.sessions, id)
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
			sess.consoleLogs = append(sess.consoleLogs, entry)
			sess.mu.Unlock()
		}
	})
}

// setupNetworkCapture installs a chromedp event listener that captures network
// requests into sess.networkLog for later retrieval by BrowserNetworkTool.
func (sess *browserSession) setupNetworkCapture() {
	updates := make(map[string]browserNetworkUpdate)

	chromedp.ListenTarget(sess.ctx, func(ev interface{}) {
		sess.mu.Lock()
		defer sess.mu.Unlock()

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
			sess.networkLog = append(sess.networkLog, entry)
		case *network.EventResponseReceived:
			requestID := string(event.RequestID)
			updated := false
			for i := len(sess.networkLog) - 1; i >= 0; i-- {
				if sess.networkLog[i].RequestID == requestID {
					sess.networkLog[i].Status = int(event.Response.Status)
					sess.networkLog[i].MimeType = event.Response.MimeType
					updated = true
					break
				}
			}
			if !updated {
				updates[requestID] = browserNetworkUpdate{
					Status:   int(event.Response.Status),
					MimeType: event.Response.MimeType,
				}
			}
		case *network.EventLoadingFailed:
			requestID := string(event.RequestID)
			for i := len(sess.networkLog) - 1; i >= 0; i-- {
				if sess.networkLog[i].RequestID == requestID {
					if sess.networkLog[i].Status == 0 {
						sess.networkLog[i].MimeType = event.ErrorText
					}
					break
				}
			}
		}
	})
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

	cfg := globalBrowserRegistry.cfg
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
	ctx, cancel := context.WithTimeout(sess.ctx, timeout)
	return ctx, cancel, nil
}
