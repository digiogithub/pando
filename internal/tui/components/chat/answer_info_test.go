package chat

import (
	"context"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/extensions"
)

// CORE-19: the line under an answer names the model only while the policy
// leaves it visible.
func TestAnswerInfoHidesModelWhenPolicyHidesIt(t *testing.T) {
	extensions.SetUIPolicyResolver(nil)
	if got := answerInfo("no-such-model", "1s"); got != "  (1s)" {
		t.Fatalf("plain = %q", got)
	}
	extensions.SetUIPolicyResolver(func(context.Context) extensions.UIPolicy {
		return extensions.UIPolicy{HiddenSections: []string{"agents.coder.model"}}
	})
	t.Cleanup(func() { extensions.SetUIPolicyResolver(nil) })
	if got := answerInfo("no-such-model", "1s"); got != " (1s)" || strings.Contains(got, "  ") {
		t.Fatalf("hidden = %q", got)
	}
}
