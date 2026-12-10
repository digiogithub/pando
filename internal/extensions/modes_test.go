package extensions

import (
	"context"
	"testing"

	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/pkg/extension"
)

// modeExt offers fixed modes and records what the decorator asked it.
type modeExt struct {
	baseExt
	modes []extension.Mode
	def   string

	sawAgent, sawMode string
}

func (e *modeExt) ExtensionInfo() extension.Info { return e.info(e) }
func (e *modeExt) Modes(context.Context) ([]extension.Mode, string) {
	return e.modes, e.def
}
func (e *modeExt) DecorateProviderRequest(_ context.Context, req extension.ProviderRequest) (map[string]string, error) {
	e.sawAgent, e.sawMode = req.Agent, req.Mode
	return nil, nil
}

func newModeExt() *modeExt {
	return &modeExt{
		baseExt: baseExt{id: "modes.test"},
		modes:   []extension.Mode{{ID: "code", Label: "Code"}, {ID: "write", Label: "Write"}},
		def:     "write",
	}
}

func resetModes(t *testing.T) {
	t.Helper()
	ResetSessionModesForTests()
	t.Cleanup(func() { SetModeProvidersForTests(nil); ResetSessionModesForTests() })
}

func TestModesAbsentWithoutProvider(t *testing.T) {
	resetModes(t)
	RegisterModes(managerWith(t))
	if ModesAvailable() {
		t.Fatal("modes reported without a provider")
	}
	if m, d := Modes(context.Background()); m != nil || d != "" {
		t.Fatalf("Modes = %v %q", m, d)
	}
	if got := SessionMode(context.Background(), "s1"); got != "" {
		t.Fatalf("SessionMode = %q", got)
	}
}

func TestSessionModeFallbacks(t *testing.T) {
	resetModes(t)
	ext := newModeExt()
	SetModeProvidersForTests([]extension.ModeProvider{ext})
	ctx := context.Background()

	if got := SessionMode(ctx, "s1"); got != "write" {
		t.Fatalf("provider default = %q", got)
	}
	if !SetSessionMode(ctx, "s1", "code") {
		t.Fatal("offered mode refused")
	}
	if got := SessionMode(ctx, "s1"); got != "code" {
		t.Fatalf("selected = %q", got)
	}
	if got := SessionMode(ctx, "s2"); got != "write" {
		t.Fatalf("other session = %q", got)
	}
	if SetSessionMode(ctx, "s1", "bogus") {
		t.Fatal("unknown mode accepted")
	}
	// The mode is withdrawn: fall back to the provider default.
	ext.modes = []extension.Mode{{ID: "write"}}
	if got := SessionMode(ctx, "s1"); got != "write" {
		t.Fatalf("withdrawn mode = %q", got)
	}
}

func TestDecoratorReceivesAgentAndMode(t *testing.T) {
	resetModes(t)
	ext := newModeExt()
	mgr := managerWith(t, ext)
	RegisterModes(mgr)
	SetSessionMode(context.Background(), "s1", "code")

	decorate := ProviderRequestDecorator(mgr)
	ctx := context.WithValue(context.Background(), tools.SessionIDContextKey, "s1")
	decorate(ctx, provider.RequestInfo{Provider: "openai", Model: "m", Agent: "coder"})
	if ext.sawAgent != "coder" || ext.sawMode != "code" {
		t.Fatalf("agent=%q mode=%q", ext.sawAgent, ext.sawMode)
	}
}
