package provider

// azure.go serves Azure OpenAI deployments through the shared OpenAI client
// (openai.go / openai_responses.go), so effort, verbosity, the request
// decorator, the SSE normaliser and debug logging all apply unchanged.
//
// Two endpoint shapes are supported:
//
//   - v1 (default, GA since August 2025): https://<res>.openai.azure.com/openai/v1/
//     (or https://<res>.services.ai.azure.com/openai/v1/). No api-version; the
//     request's "model" is the deployment name. The Responses API is available
//     here, so gpt-5*/codex/o-series models use it (encrypted reasoning,
//     prompt cache key), falling back to Chat Completions when rejected.
//   - legacy: https://<res>.openai.azure.com + AZURE_OPENAI_API_VERSION. The
//     SDK rewrites paths to /openai/deployments/<model>/...?api-version=...
//     This shape is kept for existing configurations and uses Chat Completions.
//
// The endpoint comes from the account BaseURL, then the legacy global provider
// BaseURL, then AZURE_OPENAI_ENDPOINT. The deployment name is the model's API
// id: name each deployment after its model (e.g. "gpt-5.1"), or list custom
// deployment names in the account's passthroughModels. Without an endpoint the
// client refuses every request: it never falls back to api.openai.com, which
// would leak the Azure key to another vendor.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/azure"
	"github.com/openai/openai-go/option"
)

type azureClient struct {
	*openaiClient
	// err is set when the client cannot be built safely (no endpoint); every
	// request then fails with it instead of reaching another host.
	err error
}

type AzureClient ProviderClient

// errAzureNoEndpoint is returned when no Azure endpoint is configured.
var errAzureNoEndpoint = errors.New("azure: no endpoint configured; set the account Base URL to https://<resource>.openai.azure.com/openai/v1/ (or AZURE_OPENAI_ENDPOINT)")

// azureEndpointConfig is the resolved endpoint shape of an Azure client.
type azureEndpointConfig struct {
	// baseURL is the v1 base URL (…/openai/v1/) or, in legacy mode, the bare
	// resource endpoint handed to azure.WithEndpoint.
	baseURL    string
	apiVersion string
	legacy     bool
}

// resolveAzureEndpoint picks the endpoint and mode. configured is the account
// (or legacy provider) BaseURL; envEndpoint/envVersion are the
// AZURE_OPENAI_ENDPOINT/AZURE_OPENAI_API_VERSION values.
func resolveAzureEndpoint(configured, envEndpoint, envVersion string) (azureEndpointConfig, error) {
	endpoint := strings.TrimSpace(configured)
	if endpoint == "" {
		endpoint = strings.TrimSpace(envEndpoint)
	}
	if endpoint == "" {
		return azureEndpointConfig{}, errAzureNoEndpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return azureEndpointConfig{}, errors.New("azure: invalid endpoint URL " + endpoint)
	}
	path := strings.TrimRight(u.Path, "/")
	apiVersion := strings.TrimSpace(envVersion)
	if q := u.Query().Get("api-version"); q != "" {
		apiVersion = q
	}
	isV1 := strings.HasSuffix(path, "/openai/v1")
	// Legacy shape: a dated api-version on a bare resource endpoint. An
	// explicit /openai/v1 path always wins (the v1 API takes no api-version,
	// apart from the literal "v1"/"preview" values some samples carry).
	if !isV1 && apiVersion != "" && apiVersion != "v1" && apiVersion != "preview" {
		u.RawQuery = ""
		u.Path = strings.TrimSuffix(path, "/openai")
		return azureEndpointConfig{baseURL: strings.TrimRight(u.String(), "/"), apiVersion: apiVersion, legacy: true}, nil
	}
	if !isV1 {
		path = strings.TrimSuffix(path, "/openai") + "/openai/v1"
	}
	u.Path = path + "/"
	u.RawQuery = ""
	return azureEndpointConfig{baseURL: u.String()}, nil
}

func azureConfiguredBaseURL(oo openaiOptions) string {
	if oo.baseURL != "" {
		return oo.baseURL
	}
	if cfg := config.Get(); cfg != nil {
		if p, ok := cfg.Providers[models.ProviderAzure]; ok {
			return p.BaseURL
		}
	}
	return ""
}

func newAzureClient(opts providerClientOptions) AzureClient {
	oo := openaiOptions{reasoningEffort: "medium"}
	for _, o := range opts.openaiOptions {
		o(&oo)
	}

	ep, err := resolveAzureEndpoint(azureConfiguredBaseURL(oo),
		os.Getenv("AZURE_OPENAI_ENDPOINT"), os.Getenv("AZURE_OPENAI_API_VERSION"))
	if err != nil {
		logging.Error("Azure OpenAI client not usable", "error", err)
		return &azureClient{openaiClient: &openaiClient{providerOptions: opts, options: oo}, err: err}
	}

	key := opts.apiKey
	if key == "" {
		key = os.Getenv("AZURE_OPENAI_API_KEY")
	}

	// openai.NewClient applies OPENAI_API_KEY / OPENAI_ORG_ID / OPENAI_PROJECT_ID
	// from the environment first; never forward those OpenAI credentials to
	// Azure (the token credential middleware sets its own Authorization later).
	reqOpts := []option.RequestOption{
		option.WithHeaderDel("Authorization"),
		option.WithHeaderDel("OpenAI-Organization"),
		option.WithHeaderDel("OpenAI-Project"),
	}
	if ep.legacy {
		reqOpts = append(reqOpts, azure.WithEndpoint(ep.baseURL, ep.apiVersion))
	} else {
		reqOpts = append(reqOpts, option.WithBaseURL(ep.baseURL))
	}
	switch {
	case key != "":
		// azure.WithAPIKey sends the "api-key" header and strips the
		// Authorization header the SDK would otherwise add.
		reqOpts = append(reqOpts, azure.WithAPIKey(key))
	default:
		if cred, credErr := azidentity.NewDefaultAzureCredential(nil); credErr == nil {
			reqOpts = append(reqOpts, azure.WithTokenCredential(cred))
		} else {
			logging.Warn("Azure OpenAI: no API key and no Entra ID credential", "error", credErr)
		}
	}
	for k, v := range oo.extraHeaders {
		reqOpts = append(reqOpts, option.WithHeader(k, v))
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		reqOpts = append(reqOpts, option.WithHTTPClient(&http.Client{Transport: newDebugRoundTripper(nil)}))
	}
	reqOpts = append(reqOpts,
		option.WithMiddleware(decoratorMiddleware(RequestInfo{
			Provider: string(opts.model.Provider),
			Model:    opts.model.APIModel,
			Agent:    opts.agent,
		})),
		option.WithMiddleware(sseNormalizeMimeMiddleware),
		// Pando's provider loop owns retries (shouldRetry); SDK retries would
		// multiply them.
		option.WithMaxRetries(0),
	)

	// unsupportedKey and logs read options.baseURL; record the effective one.
	oo.baseURL = ep.baseURL
	base := &openaiClient{
		providerOptions:   opts,
		options:           oo,
		client:            openai.NewClient(reqOpts...),
		responsesEligible: azureResponsesEligible(opts, oo, ep),
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Creating Azure OpenAI client", "model", opts.model.APIModel, "baseURL", ep.baseURL, "legacy", ep.legacy, "responses", base.responsesEligible)
	}
	return &azureClient{openaiClient: base}
}

// azureResponsesEligible: legacy deployments always use Chat Completions; on
// the v1 endpoint an explicit account switch wins, otherwise the same model
// families as api.openai.com use the Responses API.
func azureResponsesEligible(opts providerClientOptions, oo openaiOptions, ep azureEndpointConfig) bool {
	if ep.legacy || oo.parseThinkTags {
		return false
	}
	if oo.responsesAPI != nil {
		return *oo.responsesAPI
	}
	return models.OpenAIModelUsesResponsesAPI(opts.model.APIModel)
}

func (a *azureClient) send(ctx context.Context, msgs []message.Message, tls []tools.BaseTool) (*ProviderResponse, error) {
	if a.err != nil {
		return nil, a.err
	}
	return a.openaiClient.send(ctx, msgs, tls)
}

func (a *azureClient) stream(ctx context.Context, msgs []message.Message, tls []tools.BaseTool) <-chan ProviderEvent {
	if a.err != nil {
		ch := make(chan ProviderEvent, 1)
		ch <- ProviderEvent{Type: EventError, Error: a.err}
		close(ch)
		return ch
	}
	return a.openaiClient.stream(ctx, msgs, tls)
}
