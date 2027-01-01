package provider

import (
	"context"
	"net/http"
	"os"
	"strings"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/logging"
	"google.golang.org/genai"
)

type VertexAIClient ProviderClient

// defaultVertexLocation is used when neither the account nor the environment
// names a location. The global endpoint serves every current Gemini model
// (Gemini 3+ models are published there first) and has the most capacity.
const defaultVertexLocation = "global"

// vertexCredentialSentinel is the placeholder config.getProviderAPIKey
// returns when Vertex AI credentials come from the environment; it is not a
// real API key.
const vertexCredentialSentinel = "vertex-ai-credentials-available"

// vertexSettings resolves the Vertex AI project, location and API key. The
// provider account settings win over the environment: VERTEXAI_PROJECT /
// GOOGLE_CLOUD_PROJECT and VERTEXAI_LOCATION / GOOGLE_CLOUD_LOCATION /
// GOOGLE_CLOUD_REGION. An API key with no project selects Vertex AI express
// mode, which takes no project or location.
func vertexSettings(opts geminiOptions, apiKey string) (project, location, key string) {
	project = vertexFirstNonEmpty(opts.vertexProject, os.Getenv("VERTEXAI_PROJECT"), os.Getenv("GOOGLE_CLOUD_PROJECT"))
	location = vertexFirstNonEmpty(opts.vertexLocation, os.Getenv("VERTEXAI_LOCATION"), os.Getenv("GOOGLE_CLOUD_LOCATION"), os.Getenv("GOOGLE_CLOUD_REGION"))

	key = strings.TrimSpace(config.ResolveSecretRef(apiKey))
	if key == vertexCredentialSentinel {
		key = ""
	}
	if project != "" {
		// Project credentials (ADC) take precedence; the SDK rejects a
		// project/location together with an API key.
		if location == "" {
			location = defaultVertexLocation
		}
		return project, location, ""
	}
	if key != "" {
		return "", "", key
	}
	if location == "" {
		location = defaultVertexLocation
	}
	return "", location, ""
}

func newVertexAIClient(opts providerClientOptions) VertexAIClient {
	geminiOpts := geminiOptions{}
	for _, o := range opts.geminiOptions {
		o(&geminiOpts)
	}

	project, location, apiKey := vertexSettings(geminiOpts, opts.apiKey)
	cc := &genai.ClientConfig{
		Project:  project,
		Location: location,
		APIKey:   apiKey,
		Backend:  genai.BackendVertexAI,
		HTTPOptions: genai.HTTPOptions{
			BaseURL: geminiOpts.baseURL,
			Headers: geminiHTTPHeaders(geminiOpts.headers),
		},
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		cc.HTTPClient = &http.Client{Transport: newDebugRoundTripper(nil)}
		logging.Debug("Creating VertexAI client", "model", opts.model.APIModel, "project", project, "location", location, "express", apiKey != "")
	}

	client, err := genai.NewClient(context.Background(), cc)
	if err != nil {
		logging.Error("Failed to create VertexAI client", "error", err)
		return nil
	}

	decorateGenaiClient(client, opts)
	return &geminiClient{
		providerOptions: opts,
		options:         geminiOpts,
		client:          client,
	}
}

// decorateGenaiClient makes the client apply the request decorator. It wraps the
// HTTP client the SDK settled on instead of passing one in: given one, the SDK
// does not add the Vertex AI credentials. The SDK never shares that client.
func decorateGenaiClient(client *genai.Client, opts providerClientOptions) {
	if hc := client.ClientConfig().HTTPClient; hc != nil {
		hc.Transport = decoratingTransport{next: hc.Transport, info: opts.requestInfo()}
	}
}

// geminiHTTPHeaders converts configured headers, resolving "env:NAME" values.
func geminiHTTPHeaders(headers map[string]string) http.Header {
	if len(headers) == 0 {
		return nil
	}
	h := http.Header{}
	for k, v := range headers {
		if strings.TrimSpace(k) == "" {
			continue
		}
		h.Set(k, config.ResolveSecretRef(v))
	}
	return h
}

func vertexFirstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}
