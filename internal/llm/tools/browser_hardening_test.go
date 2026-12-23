package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/permission"
)

// ─── 1. Profile selection ────────────────────────────────────────────────────

func TestPlanBrowserProfile(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	systemDir := filepath.Join(home, ".config", "google-chrome")
	install := BrowserInstall{Type: "chrome", UserDataDir: systemDir, ProfileDir: "Default"}
	base := filepath.Join(t.TempDir(), "browser-profile")
	custom := filepath.Join(t.TempDir(), "custom-profile")

	cases := []struct {
		name     string
		cfg      config.InternalToolsConfig
		install  BrowserInstall
		base     string
		wantDir  string
		wantProf string
		isolated bool
		system   bool
		warn     bool
	}{
		{name: "default is isolated even with a detected system profile", install: install, base: base,
			wantDir: filepath.Join(base, "chrome"), isolated: true},
		{name: "explicit non-system dir", cfg: config.InternalToolsConfig{BrowserUserDataDir: custom}, install: install, base: base,
			wantDir: custom},
		{name: "auto-filled system dir without opt-in is ignored", cfg: config.InternalToolsConfig{BrowserUserDataDir: systemDir}, install: install, base: base,
			wantDir: filepath.Join(base, "chrome"), isolated: true, warn: true},
		{name: "system dir with opt-in", cfg: config.InternalToolsConfig{BrowserUserDataDir: systemDir, BrowserUseSystemProfile: true}, install: install, base: base,
			wantDir: systemDir, wantProf: "Default", system: true},
		{name: "opt-in without dir uses the detected profile", cfg: config.InternalToolsConfig{BrowserUseSystemProfile: true}, install: install, base: base,
			wantDir: systemDir, wantProf: "Default", system: true},
		{name: "opt-in without a detected profile stays isolated", cfg: config.InternalToolsConfig{BrowserUseSystemProfile: true}, install: BrowserInstall{Type: "msedge"}, base: base,
			wantDir: filepath.Join(base, "msedge"), isolated: true},
		{name: "no base dir falls back to a temp profile", install: install, base: "",
			wantDir: ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := c.cfg
			got := planBrowserProfile(&cfg, c.install, c.base)
			if got.UserDataDir != c.wantDir || got.ProfileDir != c.wantProf || got.Isolated != c.isolated || got.System != c.system || (got.Warning != "") != c.warn {
				t.Fatalf("planBrowserProfile = %+v, want dir=%q prof=%q isolated=%v system=%v warn=%v", got, c.wantDir, c.wantProf, c.isolated, c.system, c.warn)
			}
		})
	}
}

func TestBrowserProfileClaimIsExclusive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "p")
	if !claimBrowserProfile(dir, "a") {
		t.Fatal("first claim must succeed")
	}
	if !claimBrowserProfile(dir+string(filepath.Separator), "a") {
		t.Fatal("re-claim by the owner must succeed")
	}
	if claimBrowserProfile(dir, "b") {
		t.Fatal("a second session must not get a profile in use")
	}
	releaseBrowserProfile(dir, "b") // not the owner: no effect
	if claimBrowserProfile(dir, "b") {
		t.Fatal("release by a non-owner must not free the profile")
	}
	releaseBrowserProfile(dir, "a")
	if !claimBrowserProfile(dir, "b") {
		t.Fatal("released profile must be claimable")
	}
	releaseBrowserProfile(dir, "b")
}

// Closing a session releases, but never deletes, its persistent profile.
func TestShutdownReleasesButKeepsPersistentProfile(t *testing.T) {
	profile := makeProfileDir(t)
	if !claimBrowserProfile(profile, "keep") {
		t.Fatal("claim failed")
	}
	sess := newTestBrowserSession("")
	sess.profileDir = profile
	registerTestBrowserSession(t, "keep", sess)
	CloseBrowserSession("keep")
	if _, err := os.Stat(filepath.Join(profile, "Cookies")); err != nil {
		t.Fatalf("persistent profile must survive close: %v", err)
	}
	if !claimBrowserProfile(profile, "other") {
		t.Fatal("profile must be released on close")
	}
	releaseBrowserProfile(profile, "other")
}

// ─── 2. Permissions ──────────────────────────────────────────────────────────

func setupBrowserPermissionConfig(t *testing.T) {
	t.Helper()
	prev := config.Get()
	config.SetForTests(&config.Config{WorkingDir: t.TempDir()})
	t.Cleanup(func() { config.SetForTests(prev) })
}

func browserTestCtx(sessionID string) context.Context {
	ctx := context.WithValue(context.Background(), SessionIDContextKey, sessionID)
	return context.WithValue(ctx, MessageIDContextKey, "msg-1")
}

func resetBrowserOrigins(t *testing.T, sessionID string) {
	t.Helper()
	clear := func() {
		globalBrowserRegistry.mu.Lock()
		delete(globalBrowserRegistry.approvedOrigins, sessionID)
		globalBrowserRegistry.mu.Unlock()
	}
	clear()
	t.Cleanup(clear)
}

func TestBrowserOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.com/a?b":    "https://example.com",
		"http://localhost:3000/x":    "http://localhost:3000",
		"file:///etc/passwd":         "file:",
		"data:text/html,<script>":    "data:",
		"https://example.com:8443/":  "https://example.com:8443",
		"https://sub.example.com/aa": "https://sub.example.com",
	} {
		got, err := browserOrigin(in)
		if err != nil || got != want {
			t.Errorf("browserOrigin(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"example.com/no-scheme", "https:///nohost"} {
		if _, err := browserOrigin(bad); err == nil {
			t.Errorf("browserOrigin(%q) should fail", bad)
		}
	}
}

func TestBrowserNavigateDeniedNeverStartsBrowser(t *testing.T) {
	setupBrowserPermissionConfig(t)
	const sid = "nav-deny"
	resetBrowserOrigins(t, sid)
	var launched atomic.Int32
	swapLauncher(t, func(string, *config.InternalToolsConfig) (*browserSession, error) {
		launched.Add(1)
		return nil, errors.New("must not launch")
	})
	perms := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.Deny(req) })
	input, _ := json.Marshal(BrowserNavigateParams{URL: "https://evil.example/"})
	_, err := NewBrowserNavigateTool(perms).Run(browserTestCtx(sid), ToolCall{ID: "1", Name: BrowserNavigateToolName, Input: string(input)})
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("err = %v, want permission denied", err)
	}
	if launched.Load() != 0 {
		t.Fatal("browser launched despite denial")
	}
	pub := perms.Published()
	if len(pub) != 1 || pub[0].ToolName != BrowserNavigateToolName || pub[0].GrantKey != "https://evil.example" {
		t.Fatalf("published = %+v", pub)
	}
}

func TestBrowserNavigatePermissionOncePerOrigin(t *testing.T) {
	setupBrowserPermissionConfig(t)
	const sid = "nav-once"
	resetBrowserOrigins(t, sid)
	perms := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.Grant(req) })
	ctx := browserTestCtx(sid)

	for _, u := range []string{"https://a.example/1", "https://a.example/2?x", "https://b.example/"} {
		if err := requestBrowserNavigatePermission(ctx, perms, sid, u); err != nil {
			t.Fatalf("%s: %v", u, err)
		}
	}
	if got := len(perms.Published()); got != 2 {
		t.Fatalf("prompts = %d, want 2 (one per new origin)", got)
	}
	// Closing the browser session forgets the approvals.
	CloseBrowserSession(sid)
	if browserOriginApproved(sid, "https://a.example") {
		t.Fatal("approvals must end with the browser session")
	}
}

// "Allow for session" on a navigation covers only that origin.
func TestBrowserNavigateSessionGrantIsScopedToOrigin(t *testing.T) {
	setupBrowserPermissionConfig(t)
	const sid = "nav-grant"
	resetBrowserOrigins(t, sid)
	perms := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.GrantPersistant(req) })
	ctx := browserTestCtx(sid)
	if err := requestBrowserNavigatePermission(ctx, perms, sid, "https://a.example/"); err != nil {
		t.Fatal(err)
	}
	resetBrowserOrigins(t, sid) // simulate a new browser session, same pando session
	if err := requestBrowserNavigatePermission(ctx, perms, sid, "https://a.example/other"); err != nil {
		t.Fatal(err)
	}
	if got := len(perms.Published()); got != 1 {
		t.Fatalf("session grant must cover the same origin; prompts = %d", got)
	}
	if err := requestBrowserNavigatePermission(ctx, perms, sid, "https://b.example/"); err != nil {
		t.Fatal(err)
	}
	if got := len(perms.Published()); got != 2 {
		t.Fatalf("a new origin must prompt again; prompts = %d", got)
	}
}

func TestBrowserEvaluateAsksPermission(t *testing.T) {
	setupBrowserPermissionConfig(t)
	const sid = "eval-perm"
	swapLauncher(t, func(string, *config.InternalToolsConfig) (*browserSession, error) {
		return nil, errors.New("no browser in tests")
	})
	deny := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.Deny(req) })
	input, _ := json.Marshal(BrowserEvaluateParams{Expression: "document.cookie"})
	_, err := NewBrowserEvaluateTool(deny).Run(browserTestCtx(sid), ToolCall{ID: "1", Name: BrowserEvaluateToolName, Input: string(input)})
	if !errors.Is(err, permission.ErrorPermissionDenied) {
		t.Fatalf("err = %v, want permission denied", err)
	}
	if pub := deny.Published(); len(pub) != 1 || pub[0].ToolName != BrowserEvaluateToolName || pub[0].Action != browserEvaluateAction {
		t.Fatalf("published = %+v", pub)
	}

	// "Allow for session" covers later evaluations without a prompt.
	grant := newAnsweringPermissions(t, func(p permission.Service, req permission.PermissionRequest) { p.GrantPersistant(req) })
	for i := 0; i < 3; i++ {
		if err := requestBrowserEvaluatePermission(browserTestCtx(sid), grant, sid, "1+1"); err != nil {
			t.Fatal(err)
		}
	}
	if got := len(grant.Published()); got != 1 {
		t.Fatalf("prompts = %d, want 1 after allow-for-session", got)
	}
}

// ─── 3. Cancellation ─────────────────────────────────────────────────────────

func TestMergeBrowserCtxFollowsCallCtx(t *testing.T) {
	browserCtx, cancelBrowser := context.WithCancel(context.Background())
	defer cancelBrowser()

	callCtx, cancelCall := context.WithCancel(context.Background())
	ctx, cancel, err := mergeBrowserCtx(callCtx, browserCtx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	cancelCall() // Esc
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("browser action context must end when the call context ends")
	}
	if browserCtx.Err() != nil {
		t.Fatal("cancelling one call must not end the browser session")
	}

	ctx2, cancel2, _ := mergeBrowserCtx(context.Background(), browserCtx, 20*time.Millisecond)
	defer cancel2()
	select {
	case <-ctx2.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("timeout must still apply")
	}
}

// ─── 4. Screenshot clip ──────────────────────────────────────────────────────

func TestFullPageClip(t *testing.T) {
	clip, cut := fullPageClip(1280, 900.4)
	if cut || clip.Width != 1280 || clip.Height != 901 {
		t.Fatalf("small page: %+v cut=%v", clip, cut)
	}
	clip, cut = fullPageClip(3000, 50000)
	if !cut || clip.Width != browserScreenshotMaxWidth || clip.Height != browserScreenshotMaxHeight {
		t.Fatalf("big page: %+v cut=%v", clip, cut)
	}
	clip, _ = fullPageClip(0, 0)
	if clip.Width < 1 || clip.Height < 1 {
		t.Fatalf("empty page clip must be non-zero: %+v", clip)
	}
}

// ─── 5. Bounded buffers ──────────────────────────────────────────────────────

func TestRingBufferDropsOldest(t *testing.T) {
	r := newRingBuffer[int](3)
	for i := 1; i <= 5; i++ {
		r.push(i)
	}
	items, dropped := r.snapshot(false)
	if fmt.Sprint(items) != "[3 4 5]" || dropped != 2 {
		t.Fatalf("items=%v dropped=%d", items, dropped)
	}
	items, dropped = r.snapshot(true)
	if len(items) != 3 || dropped != 2 {
		t.Fatalf("snapshot before clear: %v %d", items, dropped)
	}
	items, dropped = r.snapshot(false)
	if len(items) != 0 || dropped != 0 {
		t.Fatalf("after clear: %v %d", items, dropped)
	}
}

func TestNetworkLogIsBounded(t *testing.T) {
	sess := &browserSession{networkLog: newRingBuffer[BrowserNetworkEntry](browserNetworkBufferSize)}
	handle := sess.handleNetworkEvent(make(map[string]browserNetworkUpdate))
	total := browserNetworkBufferSize + 50
	for i := 0; i < total; i++ {
		id := network.RequestID(fmt.Sprintf("r%d", i))
		handle(&network.EventRequestWillBeSent{RequestID: id, Request: &network.Request{URL: fmt.Sprintf("https://x/%d", i), Method: "GET"}})
		handle(&network.EventResponseReceived{RequestID: id, Response: &network.Response{Status: 200, MimeType: "text/html"}})
	}
	items, dropped := sess.networkLog.snapshot(false)
	if len(items) != browserNetworkBufferSize || dropped != 50 {
		t.Fatalf("len=%d dropped=%d", len(items), dropped)
	}
	last := items[len(items)-1]
	if last.URL != fmt.Sprintf("https://x/%d", total-1) || last.Status != 200 {
		t.Fatalf("newest entry = %+v", last)
	}

	resp := browserBufferedResponse(items, dropped)
	if resp.IsError || resp.Content == "" {
		t.Fatalf("buffered response: %+v", resp)
	}
}

// ─── 6. Per-session start locking ────────────────────────────────────────────

func swapLauncher(t *testing.T, fn func(string, *config.InternalToolsConfig) (*browserSession, error)) {
	t.Helper()
	prev := launchBrowser
	launchBrowser = fn
	t.Cleanup(func() { launchBrowser = prev })
}

func initTestRegistry(t *testing.T, max int) {
	t.Helper()
	globalBrowserRegistry.mu.Lock()
	prev := globalBrowserRegistry.cfg
	globalBrowserRegistry.cfg = &config.InternalToolsConfig{BrowserEnabled: true, BrowserTimeout: 10, BrowserMaxSessions: max}
	globalBrowserRegistry.mu.Unlock()
	t.Cleanup(func() {
		CloseAllBrowserSessions()
		globalBrowserRegistry.mu.Lock()
		globalBrowserRegistry.cfg = prev
		globalBrowserRegistry.mu.Unlock()
	})
}

func TestSlowBrowserStartDoesNotBlockOtherSessions(t *testing.T) {
	initTestRegistry(t, 5)
	release := make(chan struct{})
	var launches sync.Map
	swapLauncher(t, func(id string, _ *config.InternalToolsConfig) (*browserSession, error) {
		n, _ := launches.LoadOrStore(id, new(atomic.Int32))
		n.(*atomic.Int32).Add(1)
		if id == "slow" {
			<-release
		}
		return newTestBrowserSession(""), nil
	})

	slowDone := make(chan error, 2)
	for i := 0; i < 2; i++ { // two callers for the same session share one launch
		go func() {
			_, err := GetOrCreateBrowserSession("slow")
			slowDone <- err
		}()
	}

	// Wait until the slow launch is in flight.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := launches.Load("slow"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slow launch never started")
		}
		time.Sleep(5 * time.Millisecond)
	}

	fastDone := make(chan error, 1)
	go func() {
		_, err := GetOrCreateBrowserSession("fast")
		fastDone <- err
	}()
	select {
	case err := <-fastDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("another session's browser start blocked this one")
	}

	close(release)
	for i := 0; i < 2; i++ {
		if err := <-slowDone; err != nil {
			t.Fatal(err)
		}
	}
	n, _ := launches.Load("slow")
	if got := n.(*atomic.Int32).Load(); got != 1 {
		t.Fatalf("concurrent callers for one session launched %d browsers, want 1", got)
	}
}

func TestMaxSessionsCountsInFlightStarts(t *testing.T) {
	initTestRegistry(t, 1)
	release := make(chan struct{})
	swapLauncher(t, func(string, *config.InternalToolsConfig) (*browserSession, error) {
		<-release
		return newTestBrowserSession(""), nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := GetOrCreateBrowserSession("first")
		done <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		globalBrowserRegistry.mu.Lock()
		n := len(globalBrowserRegistry.starting)
		globalBrowserRegistry.mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first launch never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := GetOrCreateBrowserSession("second"); err == nil {
		t.Fatal("max sessions must count a launch in flight")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCloseWhileStartingDiscardsSession(t *testing.T) {
	initTestRegistry(t, 3)
	release := make(chan struct{})
	started := make(chan struct{})
	swapLauncher(t, func(string, *config.InternalToolsConfig) (*browserSession, error) {
		close(started)
		<-release
		return newTestBrowserSession(""), nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := GetOrCreateBrowserSession("closing")
		done <- err
	}()
	<-started
	CloseBrowserSession("closing")
	close(release)
	if err := <-done; err == nil {
		t.Fatal("a session closed while starting must not be returned")
	}
	globalBrowserRegistry.mu.Lock()
	_, exists := globalBrowserRegistry.sessions["closing"]
	globalBrowserRegistry.mu.Unlock()
	if exists {
		t.Fatal("closed session must not be registered")
	}
}
