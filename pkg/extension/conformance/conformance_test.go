package conformance_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/pkg/extension/conformance"
)

// recorder is a TB that records failures instead of failing the test, so the
// kit's own failure reports can be asserted.
type recorder struct {
	testing.TB
	errs  []string
	fatal bool
}

func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}
func (r *recorder) Fatalf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
	r.fatal = true
}

func lock(t *testing.T, paths ...string) {
	t.Helper()
	conformance.Lock(t, paths...)
}

func TestGuardRefusesALockedPath(t *testing.T) {
	lock(t, "mcpServers")
	conformance.Assert(t, "mcpServers.docs", conformance.Guard())
}

func TestAssertReportsEveryWriterThatAcceptsOrFailsElsewhere(t *testing.T) {
	lock(t, "mcpServers")
	rec := &recorder{TB: t}
	conformance.Assert(rec, "mcpServers",
		conformance.Guard(),
		conformance.Func("leaky writer", func(context.Context, string) error { return nil }),
		conformance.Func("broken writer", func(context.Context, string) error { return errors.New("boom") }),
		conformance.Func("good writer", func(context.Context, string) error { return config.ErrIfLocked("mcpServers") }),
	)
	if len(rec.errs) != 2 ||
		!strings.Contains(rec.errs[0], "leaky writer accepted") ||
		!strings.Contains(rec.errs[1], "broken writer failed for a reason other than the lock") {
		t.Fatalf("report = %q, want one entry for the leaky and one for the broken writer", rec.errs)
	}
}

func TestAssertRefusesToProveNothing(t *testing.T) {
	config.IsolateForTests(t)
	if _, err := config.Load(t.TempDir(), false); err != nil {
		t.Fatal(err)
	}
	rec := &recorder{TB: t}
	conformance.Assert(rec, "mcpServers", conformance.Guard())
	if !rec.fatal || !strings.Contains(rec.errs[0], "is not locked") {
		t.Fatalf("report = %q, want a failure saying the path is not locked", rec.errs)
	}
	rec = &recorder{TB: t}
	conformance.Assert(rec, "mcpServers")
	if !rec.fatal {
		t.Fatal("no writers must be a failure")
	}
}

func TestHTTPCountsOnlyTheLockedConflictAsARefusal(t *testing.T) {
	lock(t, "mcpServers")
	build := func(string) conformance.Request {
		return conformance.Request{Method: http.MethodPut, Target: "/x", Body: `{}`}
	}
	reply := func(code int, body string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		})
	}
	conformance.Assert(t, "mcpServers",
		conformance.HTTP("locked 409", reply(http.StatusConflict, `{"code":"config_key_locked"}`), build))

	rec := &recorder{TB: t}
	conformance.Assert(rec, "mcpServers",
		conformance.HTTP("accepting", reply(http.StatusOK, `{}`), build),
		conformance.HTTP("bad request", reply(http.StatusBadRequest, `{}`), build),
		conformance.HTTP("unrelated conflict", reply(http.StatusConflict, `{"code":"other"}`), build),
	)
	if len(rec.errs) != 3 {
		t.Fatalf("report = %q, want all three writers flagged", rec.errs)
	}
}

func TestToolTextRecognisesTheCoreWording(t *testing.T) {
	lock(t, "mcpServers")
	conformance.Assert(t, "mcpServers", conformance.ToolText("tool", func(_ context.Context, path string) (string, bool, error) {
		return config.ErrIfLocked(path).Error(), true, nil
	}))
	rec := &recorder{TB: t}
	conformance.Assert(rec, "mcpServers", conformance.ToolText("tool with its own words", func(context.Context, string) (string, bool, error) {
		return "not allowed", true, nil
	}))
	if len(rec.errs) != 1 {
		t.Fatalf("report = %q, want the home-made refusal flagged", rec.errs)
	}
}
