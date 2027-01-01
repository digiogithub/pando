package llmproxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/hostgate"
)

// gateMiddleware refuses the routes that reach a provider while the host's
// start-up gate is closed, and cuts a request in flight when it closes. They
// are the POST routes; health, info and the model list stay available. It sits
// in front of the handlers because passthrough and embeddings call upstream
// without going through Pando's provider layer, which has its own check.
//
// The status is 403 with the gate's own message: clients retry a 5xx, and a 401
// would make them ask for another key.
func gateMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			next.ServeHTTP(w, r)
			return
		}
		anthropic := strings.HasPrefix(r.URL.Path, "/v1/messages")
		if err := hostgate.Check(r.Context()); err != nil {
			writeGateRefusal(w, anthropic, err)
			return
		}
		ctx, release := hostgate.Context(r.Context())
		defer release()
		gw := &gateWriter{ResponseWriter: w, refusal: func() error { return hostgate.Refusal(ctx) }}
		next.ServeHTTP(gw, r.WithContext(ctx))

		// The handlers take a cancelled context for a client that left and end
		// quietly, which this client would read as an empty success.
		refusal := hostgate.Refusal(ctx)
		switch {
		case refusal == nil:
		case !gw.wrote:
			writeGateRefusal(w, anthropic, refusal)
		case gw.stream:
			writeGateStreamError(w, anthropic, refusal)
		default:
			// Part of a plain body is out: only a broken connection tells the
			// client that the rest is missing.
			panic(http.ErrAbortHandler)
		}
	})
}

func writeGateRefusal(w http.ResponseWriter, anthropic bool, refusal error) {
	w.Header().Del("Content-Length")
	w.Header().Del("Content-Encoding")
	if anthropic {
		writeAnthropicErrorType(w, http.StatusForbidden, "permission_error", refusal.Error())
		return
	}
	writeJSON(w, http.StatusForbidden, gateErrorBody(refusal))
}

func gateErrorBody(refusal error) map[string]any {
	return map[string]any{
		"error": map[string]string{"message": refusal.Error(), "type": "permission_error"},
	}
}

func writeGateStreamError(w http.ResponseWriter, anthropic bool, refusal error) {
	body := gateErrorBody(refusal)
	event := ""
	if anthropic {
		body["type"] = "error"
		event = "event: error\n"
	}
	payload, _ := json.Marshal(body)
	// The blank line first ends an event that was cut half-way.
	_, _ = fmt.Fprintf(w, "\n\n%sdata: %s\n\n", event, payload)
	_ = http.NewResponseController(w).Flush()
}

// gateWriter holds back what a handler writes once the gate closed, so that the
// error it makes up for a cancelled upstream call (a 502, which clients retry)
// or a clean end of stream does not reach the client.
type gateWriter struct {
	http.ResponseWriter
	refusal func() error
	wrote   bool
	stream  bool
}

func (g *gateWriter) WriteHeader(status int) {
	if !g.wrote && g.refusal() != nil {
		return
	}
	if status >= http.StatusOK {
		g.wrote = true
		g.stream = strings.HasPrefix(g.Header().Get("Content-Type"), "text/event-stream")
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *gateWriter) Write(p []byte) (int, error) {
	if g.refusal() != nil {
		return len(p), nil
	}
	if !g.wrote {
		g.WriteHeader(http.StatusOK)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gateWriter) Flush() {
	if g.refusal() == nil {
		_ = http.NewResponseController(g.ResponseWriter).Flush()
	}
}

func (g *gateWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }
