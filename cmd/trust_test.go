package cmd

import (
	"io"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

func TestAskProjectTrustNeedsAYes(t *testing.T) {
	for answer, want := range map[string]bool{"y\n": true, "YES\n": true, "\n": false, "n\n": false, "": false, "yep\n": false} {
		if got := askProjectTrust(strings.NewReader(answer), io.Discard, []config.UntrustedFile{{Path: "x"}}); got != want {
			t.Errorf("%q = %v", answer, got)
		}
	}
}
