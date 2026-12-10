package extension

import (
	"errors"
	"strings"
	"testing"
)

// TestGateClosedErrorMatchesTheSentinelAndSpeaksToAPerson: a surface that
// receives the error can branch on errors.Is and show the message as is.
func TestGateClosedErrorMatchesTheSentinelAndSpeaksToAPerson(t *testing.T) {
	var err error = &GateClosedError{State: GateState{Reason: "signin_required", Title: "Sign in", Message: "Sign in to continue."}}
	if !errors.Is(err, ErrGateClosed) {
		t.Error("a GateClosedError does not match ErrGateClosed")
	}
	if got := err.Error(); got != "Sign in to continue." {
		t.Errorf("Error() = %q, want the message", got)
	}
	if got := (&GateClosedError{State: GateState{Title: "Sign in"}}).Error(); got != "Sign in" {
		t.Errorf("Error() = %q, want the title when there is no message", got)
	}
	if got := (&GateClosedError{State: GateState{Reason: "signin_required"}}).Error(); !strings.Contains(got, "signin_required") {
		t.Errorf("Error() = %q, want the reason as a last resort", got)
	}
	if got := (&GateClosedError{}).Error(); got != ErrGateClosed.Error() {
		t.Errorf("Error() = %q, want the sentinel text", got)
	}
}
