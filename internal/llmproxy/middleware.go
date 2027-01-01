package llmproxy

import (
	"context"
	"net/http"
	"strings"

	"github.com/digiogithub/pando/internal/hostgate"
)

// corsMiddleware sets CORS headers to allow all origins, methods, and headers.
func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Requested-With, x-api-key, anthropic-version, anthropic-beta")
		w.Header().Set("Access-Control-Max-Age", "86400")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

// authMiddleware enforces Bearer token authentication when apiKey is non-empty.
// The /health endpoint is always exempt from authentication.
func authMiddleware(apiKey string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Skip auth for health check
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}

		// Skip auth when no key is configured
		if apiKey == "" {
			next.ServeHTTP(w, r)
			return
		}

		// Accept either OpenAI-style "Authorization: Bearer <key>" or
		// Anthropic-style "x-api-key: <key>".
		var token string
		if authHeader := r.Header.Get("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
			token = strings.TrimPrefix(authHeader, "Bearer ")
		} else if xKey := r.Header.Get("x-api-key"); xKey != "" {
			token = xKey
		} else {
			http.Error(w, `{"error":{"message":"missing or invalid Authorization header","type":"invalid_request_error"}}`, http.StatusUnauthorized)
			return
		}

		if token != apiKey {
			http.Error(w, `{"error":{"message":"invalid API key","type":"invalid_request_error"}}`, http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(w, r)
	})
}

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
		if err := hostgate.Check(r.Context()); err != nil {
			if strings.HasPrefix(r.URL.Path, "/v1/messages") {
				writeAnthropicErrorType(w, http.StatusForbidden, "permission_error", err.Error())
				return
			}
			writeJSON(w, http.StatusForbidden, map[string]any{
				"error": map[string]string{"message": err.Error(), "type": "permission_error"},
			})
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer hostgate.OnClose(cancel)()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
