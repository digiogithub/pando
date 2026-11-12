package api

import (
	"net/http"
	"testing"

	"github.com/digiogithub/pando/pkg/extension/conformance"
)

// TestLockedDecisionModelIsRefusedByTheLocalWriters runs the write-path
// conformance kit on one locked path through the core configuration guard and
// the HTTP PUT handler. The terminal settings screen and the desktop client
// are not driven from a Go test and are not covered here.
func TestLockedDecisionModelIsRefusedByTheLocalWriters(t *testing.T) {
	s := loadAutoModeConfig(t)
	conformance.Lock(t, "decisionModel")

	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/config/decision-model", s.handleConfigDecisionModel)

	conformance.Assert(t, "decisionModel",
		conformance.Guard(),
		conformance.HTTP("PUT /api/v1/config/decision-model", mux, func(string) conformance.Request {
			return conformance.Request{
				Method: http.MethodPut,
				Target: "/api/v1/config/decision-model",
				Body:   `{"router":{"provider":"ollama","model":"tev1:0.8b"},"timeoutMs":1500}`,
			}
		}),
	)
}
