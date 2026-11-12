package extension

import (
	"context"
	"testing"
)

type modeExt struct{}

func (modeExt) ExtensionInfo() Info { return Info{} }

func (modeExt) Modes(context.Context) ([]Mode, string) {
	return []Mode{{ID: "code", Label: "Code", Description: "Write code"}}, "code"
}

// TestModeContractCompiles pins the ModeProvider shape and the request fields
// other modules build against.
func TestModeContractCompiles(t *testing.T) {
	var _ ModeProvider = modeExt{}
	r := ProviderRequest{Provider: "p", Model: "m", Agent: "coder", Mode: "code"}
	if r.Agent != "coder" || r.Mode != "code" {
		t.Fatal("fields lost")
	}
}
