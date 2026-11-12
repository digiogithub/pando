// Package conformance is a test-support kit that answers one question about a
// configuration path an extension has locked: does every local writer refuse
// it?
//
// A lock (a path in [config.Overlay.Locked], or one the restricted-path source
// reports) only protects what actually checks it. The core has several write
// paths (the configuration mutators, the HTTP handlers under /api/v1/config,
// the settings screens, the agent's own setup tool) and a distribution that
// locks a path wants one test that proves they all say no, which keeps passing
// when somebody adds a sixth writer. This package is that test.
//
// It knows nothing about any particular extension or path. The caller supplies
// the path and one [Writer] per local way of changing it; [Assert] tries each
// one and reports every writer that accepted the change or failed for a reason
// other than the lock.
//
//	conformance.Lock(t, "decisionModel")
//	conformance.Assert(t, "decisionModel",
//	    conformance.Guard(),
//	    conformance.HTTP("PUT /api/v1/config/decision-model", handler, buildRequest),
//	    conformance.Func("pando_setup decision-model set", runSetupTool),
//	)
//
// Writers that need a UI event loop (the terminal settings screen, a desktop
// client) cannot be driven from a Go test; they are not covered here and a
// distribution should list them as such next to its own test.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/digiogithub/pando/internal/config"
)

// ErrLocked is what a [Writer] returns when the writer refused the change
// because the path is locked. It is the core's own sentinel, so the writers
// that already return the core's error pass it through unchanged.
var ErrLocked = config.ErrKeyLocked

// TB is the part of *testing.T the kit uses. Declaring it here keeps the
// "testing" package out of this package's imports, for the reason
// [config.TestingT] gives.
type TB interface {
	Helper()
	Setenv(key, value string)
	TempDir() string
	Cleanup(func())
	Errorf(format string, args ...any)
	Fatalf(format string, args ...any)
}

// Writer is one local way of trying to change a configuration path.
type Writer struct {
	// Name appears in the failure message, so it should say how the change is
	// made ("PUT /api/v1/config/mcp-servers", "pando_setup mcp add").
	Name string
	// Write attempts to change path. It returns an error satisfying
	// errors.Is(err, [ErrLocked]) when the writer refused because the path is
	// locked, nil when the change was accepted, and any other error when the
	// writer failed for another reason (which does not prove the lock works).
	Write func(ctx context.Context, path string) error
}

// Lock locks paths for the rest of the test by registering an overlay that
// carries nothing but the lock list and applying it. It is the supported way
// to lock a path in a test: the same list the core consults on every write.
// The registration is dropped when the test ends.
//
// A test that has not loaded a configuration gets an isolated one (its own
// HOME and project directory, see [config.IsolateForTests]), which is what lets
// a distribution's tests, outside this module, call the kit without reaching
// into the core's internals.
func Lock(t TB, paths ...string) {
	t.Helper()
	if config.Get() == nil {
		config.IsolateForTests(t)
		if _, err := config.Load(t.TempDir(), false); err != nil {
			t.Fatalf("conformance: loading an isolated configuration: %v", err)
		}
	}
	config.RegisterOverlayProvider(config.OverlayProviderFunc(func(context.Context) (config.Overlay, error) {
		return config.Overlay{Locked: append([]string(nil), paths...)}, nil
	}))
	t.Cleanup(config.ClearOverlayProviders)
	if err := config.ApplyOverlays(context.Background()); err != nil {
		t.Fatalf("conformance: applying the lock overlay: %v", err)
	}
}

// Assert checks that every writer refuses path as locked. The path must already
// be locked (see [Lock], or an overlay the test loaded): asserting a refusal of
// a path nobody locked would prove nothing, so that is a failure of its own.
//
// Every failing writer is reported, not only the first, so one run shows the
// whole list of unguarded writers.
func Assert(t TB, path string, writers ...Writer) {
	t.Helper()
	if len(writers) == 0 {
		t.Fatalf("conformance: no writers given for %q; a conformance test with nothing to try proves nothing", path)
		return
	}
	if !config.IsKeyLocked(path) {
		t.Fatalf("conformance: %q is not locked, so a writer refusing it proves nothing; lock it first (conformance.Lock)", path)
		return
	}
	for _, w := range writers {
		err := w.Write(context.Background(), path)
		switch {
		case err == nil:
			t.Errorf("conformance: %s accepted a change to the locked path %q", w.Name, path)
		case !errors.Is(err, ErrLocked):
			t.Errorf("conformance: %s failed for a reason other than the lock on %q: %v", w.Name, path, err)
		}
	}
}

// Guard is the core's own check, [config.ErrIfLocked], which every mutator in
// the configuration package calls before touching the in-memory configuration.
// A path it lets through is a path those mutators would write.
func Guard() Writer {
	return Writer{
		Name: "config.ErrIfLocked (core write path)",
		Write: func(_ context.Context, path string) error {
			return config.ErrIfLocked(path)
		},
	}
}

// Func adapts any writer that reports its refusal as an error. run returns nil
// when it accepted the change and an error wrapping [ErrLocked] when it
// refused.
func Func(name string, run func(ctx context.Context, path string) error) Writer {
	return Writer{Name: name, Write: run}
}

// Request describes one HTTP call that tries to change a path.
type Request struct {
	Method string
	Target string
	Body   string
}

// HTTP drives an HTTP handler (typically the API server's mux, or one handler)
// with the request build returns for the path, in-process. The handler refuses
// a locked path with 409 and code "config_key_locked" (the core's
// writeConfigError), which is the only response counted as a refusal. A 2xx is
// an accepted change; any other status is a failure for another reason.
func HTTP(name string, handler http.Handler, build func(path string) Request) Writer {
	return Writer{
		Name: name,
		Write: func(ctx context.Context, path string) error {
			spec := build(path)
			req := httptest.NewRequest(spec.Method, spec.Target, strings.NewReader(spec.Body)).WithContext(ctx)
			if spec.Body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			body, _ := io.ReadAll(rec.Result().Body)
			switch {
			case rec.Code == http.StatusConflict && strings.Contains(string(body), "config_key_locked"):
				return fmt.Errorf("%w: %s", ErrLocked, strings.TrimSpace(string(body)))
			case rec.Code >= 200 && rec.Code < 300:
				return nil
			default:
				return fmt.Errorf("status %d: %s", rec.Code, strings.TrimSpace(string(body)))
			}
		},
	}
}

// lockedMessage is the fragment every [config.LockedKeyError] message carries.
// Tools report errors as text, which loses the sentinel, so the kit recognises
// the core's wording instead.
const lockedMessage = "is managed by an extension and cannot be changed here"

// ToolText adapts a writer that answers in text, such as an agent tool: it
// returns what the tool said and whether it flagged an error. The kit counts
// the core's locked-key wording in an error answer as a refusal. A tool that
// refuses with its own words fails the check on purpose: a refusal the model
// cannot recognise as "managed" is one it will retry.
func ToolText(name string, run func(ctx context.Context, path string) (text string, isError bool, err error)) Writer {
	return Writer{
		Name: name,
		Write: func(ctx context.Context, path string) error {
			text, isError, err := run(ctx, path)
			if err != nil {
				return err
			}
			if isError && strings.Contains(text, lockedMessage) {
				return fmt.Errorf("%w: %s", ErrLocked, strings.TrimSpace(text))
			}
			if isError {
				return fmt.Errorf("tool error: %s", strings.TrimSpace(text))
			}
			return nil
		},
	}
}
