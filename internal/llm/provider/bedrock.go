package provider

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/message"
)

// bedrockInferenceProfileEnv overrides the cross-region inference profile
// prefix put in front of Bedrock model IDs: "global", a geography ("us", "eu",
// "jp", "au", "apac", "in", "us-gov") or "none" to send the base model ID
// unchanged (in-region or provisioned throughput).
const bedrockInferenceProfileEnv = "PANDO_BEDROCK_INFERENCE_PROFILE"

// bedrockDefaultRegion is used when neither the environment nor the AWS shared
// config names a region.
const bedrockDefaultRegion = "us-east-1"

// bedrockKnownPrefixes are the inference profile prefixes AWS uses for
// Anthropic models. An ID that already starts with one of them (followed by
// "anthropic.") is sent as configured.
var bedrockKnownPrefixes = map[string]bool{
	"global": true, "us": true, "eu": true, "apac": true, "jp": true,
	"au": true, "in": true, "ca": true, "us-gov": true,
}

type bedrockOptions struct {
	// reasoningEffort is the resolved effort for Converse models with an
	// effort control (gpt-oss reasoning_effort, Nova 2 maxReasoningEffort).
	reasoningEffort string
	// disableCache drops the Converse cachePoint blocks.
	disableCache bool
	// baseURL overrides the bedrock-runtime endpoint (VPC endpoint, proxy,
	// tests).
	baseURL string
	// runtime replaces the bedrock-runtime client (tests).
	runtime bedrockRuntimeAPI
	// httpClient replaces the SDK HTTP client (tests).
	httpClient *http.Client
}

type BedrockOption func(*bedrockOptions)

// WithBedrockReasoningEffort sets the reasoning effort sent to Converse
// models that take one (low/medium/high; minimal maps to low, xhigh/max to
// high, none/off disables reasoning where the model allows it).
func WithBedrockReasoningEffort(effort string) BedrockOption {
	return func(o *bedrockOptions) { o.reasoningEffort = effort }
}

// WithBedrockDisableCache stops the Converse client from adding prompt cache
// checkpoints.
func WithBedrockDisableCache() BedrockOption {
	return func(o *bedrockOptions) { o.disableCache = true }
}

// WithBedrockBaseURL overrides the bedrock-runtime endpoint URL.
func WithBedrockBaseURL(baseURL string) BedrockOption {
	return func(o *bedrockOptions) { o.baseURL = strings.TrimSpace(baseURL) }
}

// withBedrockRuntime injects a bedrock-runtime client (tests).
func withBedrockRuntime(api bedrockRuntimeAPI) BedrockOption {
	return func(o *bedrockOptions) { o.runtime = api }
}

type bedrockClient struct {
	providerOptions providerClientOptions
	options         bedrockOptions
	childProvider   ProviderClient
	// initErr explains why childProvider is nil (AWS config load failure).
	initErr error
}

type BedrockClient ProviderClient

// bedrockProfileRegion reads the region from the AWS shared config/profile
// (AWS_PROFILE, ~/.aws/config). It is a variable so tests can stub it.
var bedrockProfileRegion = func() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return ""
	}
	return cfg.Region
}

// bedrockRegion resolves the AWS region the same way the AWS SDK does:
// AWS_REGION, AWS_DEFAULT_REGION, then the shared config profile.
func bedrockRegion() string {
	if r := strings.TrimSpace(os.Getenv("AWS_REGION")); r != "" {
		return r
	}
	if r := strings.TrimSpace(os.Getenv("AWS_DEFAULT_REGION")); r != "" {
		return r
	}
	if r := strings.TrimSpace(bedrockProfileRegion()); r != "" {
		return r
	}
	return bedrockDefaultRegion
}

// bedrockGeoPrefix maps an AWS region to its geographic inference profile
// prefix (AWS model cards, "Geo inference details", 2026-12). "" means the
// region has no geographic profile for Claude.
func bedrockGeoPrefix(region string) string {
	r := strings.ToLower(strings.TrimSpace(region))
	switch {
	case strings.HasPrefix(r, "us-gov-"):
		return "us-gov"
	case strings.HasPrefix(r, "us-"), r == "ca-central-1":
		return "us"
	case strings.HasPrefix(r, "eu-"):
		return "eu"
	case r == "ap-northeast-1", r == "ap-northeast-3":
		return "jp"
	case r == "ap-southeast-2", r == "ap-southeast-4", r == "ap-southeast-6":
		return "au"
	case r == "ap-south-1", r == "ap-south-2":
		return "in"
	case strings.HasPrefix(r, "ap-"):
		return "apac"
	}
	return ""
}

// bedrockModelVersion parses a Bedrock model ID into family and version
// (major*100+minor); ok is false for non-Claude IDs.
func bedrockModelVersion(apiModel string) (family string, v int, ok bool) {
	family, major, minor, ok := models.ParseAnthropicModelID(apiModel)
	return family, major*100 + minor, ok
}

// bedrockModelHasGlobal reports whether AWS offers a global. profile for the
// model: Claude Sonnet 4 and every Claude 4.5+ model except Opus 4.1.
func bedrockModelHasGlobal(apiModel string) bool {
	family, v, ok := bedrockModelVersion(apiModel)
	if !ok {
		return false
	}
	return v >= 405 || (family == "sonnet" && v == 400)
}

// bedrockModelHasGeo reports whether the model has the given geographic profile
// (platform.claude.com bedrock-runtime "API model IDs" table, 2026-12-26).
func bedrockModelHasGeo(apiModel, geo string) bool {
	family, v, ok := bedrockModelVersion(apiModel)
	if !ok {
		return false
	}
	if v < 405 {
		// Legacy models (Claude 3.x, 4.0, 4.1) keep their historical
		// us/eu/apac profiles.
		return geo == "us" || geo == "eu" || geo == "apac" || geo == "us-gov"
	}
	switch geo {
	case "us", "us-gov":
		return true
	case "apac", "in":
		// Current models replaced apac with jp/au; "in" exists only for a few.
		return false
	}
	// Fable / Mythos and the 5.6 generation: global and us only.
	if family == "fable" || family == "mythos" || v >= 506 {
		return false
	}
	switch geo {
	case "eu":
		return true
	case "jp":
		// No jp profile for Opus 4.5 / 4.6 / 5 or Sonnet 5.
		return !(family == "opus" && (v == 405 || v == 406 || v == 500)) &&
			!(family == "sonnet" && v == 500)
	case "au":
		return !(family == "opus" && v == 405)
	}
	return false
}

// bedrockInferencePrefix picks the inference profile prefix for apiModel
// called from region. override (PANDO_BEDROCK_INFERENCE_PROFILE) wins; "none"
// disables prefixing. Otherwise the region's geographic profile is used (data
// stays in that geography), falling back to global when the model has no
// profile for that geography, and finally to the legacy "apac" profile.
func bedrockInferencePrefix(region, apiModel, override string) string {
	switch o := strings.ToLower(strings.TrimSpace(override)); o {
	case "":
	case "none", "off", "false", "0":
		return ""
	default:
		return o
	}
	geo := bedrockGeoPrefix(region)
	if geo == "jp" || geo == "au" || geo == "in" {
		if !bedrockModelHasGeo(apiModel, geo) && !bedrockModelHasGlobal(apiModel) {
			// Legacy models served Asia Pacific through apac.
			geo = "apac"
		}
	}
	if geo != "" && bedrockModelHasGeo(apiModel, geo) {
		return geo
	}
	if geo == "us-gov" {
		// GovCloud has no global profile.
		return geo
	}
	if bedrockModelHasGlobal(apiModel) {
		return "global"
	}
	return geo
}

// bedrockHasProfilePrefix reports whether apiModel is already an inference
// profile ID (us.anthropic..., global.anthropic...) or an ARN.
func bedrockHasProfilePrefix(apiModel string) bool {
	if strings.HasPrefix(apiModel, "arn:") {
		return true
	}
	head, rest, ok := strings.Cut(apiModel, ".")
	return ok && bedrockKnownPrefixes[strings.ToLower(head)] && strings.HasPrefix(rest, "anthropic.")
}

// bedrockModelID returns the model ID to send: the configured ID unchanged when
// it already names a profile, else prefix + "." + ID.
func bedrockModelID(apiModel, prefix string) string {
	if prefix == "" || bedrockHasProfilePrefix(apiModel) {
		return apiModel
	}
	return prefix + "." + apiModel
}

// bedrockSupportsPromptCaching reports whether Bedrock accepts cache_control
// for the model: Claude 3.5 Haiku, 3.7 Sonnet and every Claude 4+ model.
// Claude 3 Haiku/Opus and 3.5 Sonnet reject it.
func bedrockSupportsPromptCaching(apiModel string) bool {
	family, v, ok := bedrockModelVersion(apiModel)
	if !ok {
		return false
	}
	return v >= 307 || (family == "haiku" && v == 305)
}

// bedrockIsClaude reports whether a Bedrock model ID (base, profile or ARN)
// names an Anthropic model, which keeps the Anthropic SDK path.
func bedrockIsClaude(apiModel string) bool {
	return strings.Contains(apiModel, "anthropic.")
}

func newBedrockClient(opts providerClientOptions) BedrockClient {
	bedrockOpts := bedrockOptions{}
	for _, o := range opts.bedrockOptions {
		o(&bedrockOpts)
	}

	region := bedrockRegion()

	if !bedrockIsClaude(opts.model.APIModel) {
		// Every other model family goes through the Converse API. Its ID is
		// sent as configured: many of them are on-demand in-region and have
		// no profile; the client switches to a profile only when Bedrock asks
		// for one (bedrock_converse.go).
		if cfg := config.Get(); cfg != nil && cfg.Debug {
			logging.Debug("Creating Bedrock Converse client", "model", opts.model.APIModel, "region", region)
		}
		child, err := newBedrockConverseClient(opts, bedrockOpts, region)
		if err != nil {
			return &bedrockClient{providerOptions: opts, options: bedrockOpts, initErr: err}
		}
		return &bedrockClient{providerOptions: opts, options: bedrockOpts, childProvider: child}
	}

	prefix := bedrockInferencePrefix(region, opts.model.APIModel, os.Getenv(bedrockInferenceProfileEnv))
	opts.model.APIModel = bedrockModelID(opts.model.APIModel, prefix)

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Creating Bedrock client", "model", opts.model.APIModel, "region", region, "profile", prefix)
	}

	anthropicOpts := opts
	anthropicOpts.anthropicOptions = append(anthropicOpts.anthropicOptions, WithAnthropicBedrock(true))
	if !bedrockSupportsPromptCaching(opts.model.APIModel) {
		anthropicOpts.anthropicOptions = append(anthropicOpts.anthropicOptions, WithAnthropicDisableCache())
	}
	return &bedrockClient{
		providerOptions: opts,
		options:         bedrockOpts,
		childProvider:   newAnthropicClient(anthropicOpts),
	}
}

func (b *bedrockClient) unavailable() error {
	if b.initErr != nil {
		return b.initErr
	}
	return errors.New("unsupported model for bedrock provider")
}

func (b *bedrockClient) send(ctx context.Context, messages []message.Message, tools []tools.BaseTool) (*ProviderResponse, error) {
	if b.childProvider == nil {
		return nil, b.unavailable()
	}
	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Bedrock send delegating to child provider", "model", b.providerOptions.model.APIModel)
	}
	return b.childProvider.send(ctx, messages, tools)
}

func (b *bedrockClient) stream(ctx context.Context, messages []message.Message, tools []tools.BaseTool) <-chan ProviderEvent {
	eventChan := make(chan ProviderEvent)

	if b.childProvider == nil {
		go func() {
			eventChan <- ProviderEvent{
				Type:  EventError,
				Error: b.unavailable(),
			}
			close(eventChan)
		}()
		return eventChan
	}

	if cfg := config.Get(); cfg != nil && cfg.Debug {
		logging.Debug("Bedrock stream delegating to child provider", "model", b.providerOptions.model.APIModel)
	}
	return b.childProvider.stream(ctx, messages, tools)
}
