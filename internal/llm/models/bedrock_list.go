package models

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrock"
	bedrocktypes "github.com/aws/aws-sdk-go-v2/service/bedrock/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/auth/bearer"
)

// BedrockCredentialsSentinel is the placeholder API key the configuration
// layer stores for a Bedrock provider whose credentials come from the AWS
// chain (environment, profile, SSO, instance role). It is not a key.
const BedrockCredentialsSentinel = "aws-credentials-available"

// BedrockDefaultRegion is used when neither the environment nor the AWS
// shared config names a region.
const BedrockDefaultRegion = "us-east-1"

// BedrockAPIKey returns the Amazon Bedrock API key carried by a provider
// account's apiKey field, or "" when the account relies on the AWS
// credential chain. Bedrock API keys are bearer tokens sent instead of a
// SigV4 signature; the AWS SDK also picks one up from
// AWS_BEARER_TOKEN_BEDROCK on its own.
func BedrockAPIKey(apiKey string) string {
	k := strings.TrimSpace(apiKey)
	if k == "" || k == BedrockCredentialsSentinel {
		return ""
	}
	return k
}

// bedrockConfigLoadTimeout bounds LoadDefaultConfig, which may read shared
// files and, for some profiles, call SSO/STS.
const bedrockConfigLoadTimeout = 5 * time.Second

// LoadBedrockAWSConfig loads the AWS configuration used by Bedrock clients:
// the default credential chain, with region (when non-empty) overriding the
// configured one and falling back to BedrockDefaultRegion. It never blocks
// for longer than a few seconds.
func LoadBedrockAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	ctx, cancel := context.WithTimeout(ctx, bedrockConfigLoadTimeout)
	defer cancel()
	var opts []func(*awsconfig.LoadOptions) error
	if r := strings.TrimSpace(region); r != "" {
		opts = append(opts, awsconfig.WithRegion(r))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return aws.Config{}, err
	}
	if cfg.Region == "" {
		cfg.Region = BedrockDefaultRegion
	}
	return cfg, nil
}

// BedrockStaticToken returns a bearer token provider for a Bedrock API key.
func BedrockStaticToken(key string) bearer.TokenProvider {
	return bearer.TokenProviderFunc(func(context.Context) (bearer.Token, error) {
		return bearer.Token{Value: key}, nil
	})
}

// bedrockControlAPI is the part of the Bedrock control-plane client the
// listing uses; tests replace it with a fake.
type bedrockControlAPI interface {
	ListFoundationModels(ctx context.Context, in *bedrock.ListFoundationModelsInput, optFns ...func(*bedrock.Options)) (*bedrock.ListFoundationModelsOutput, error)
	ListInferenceProfiles(ctx context.Context, in *bedrock.ListInferenceProfilesInput, optFns ...func(*bedrock.Options)) (*bedrock.ListInferenceProfilesOutput, error)
}

// newBedrockControlClient builds the control-plane client for a listing. It
// is a variable so tests can inject a fake without AWS credentials.
var newBedrockControlClient = func(ctx context.Context, apiKey string) (bedrockControlAPI, string, error) {
	cfg, err := LoadBedrockAWSConfig(ctx, os.Getenv("AWS_REGION"))
	if err != nil {
		return nil, "", err
	}
	client := bedrock.NewFromConfig(cfg, func(o *bedrock.Options) {
		if key := BedrockAPIKey(apiKey); key != "" {
			o.BearerAuthTokenProvider = BedrockStaticToken(key)
			o.AuthSchemePreference = []string{"httpBearerAuth"}
		}
		// Listing is best effort and runs on every refresh: one attempt.
		o.RetryMaxAttempts = 1
	})
	return client, cfg.Region, nil
}

// bedrockListTimeout bounds a whole listing (both calls and pagination), so a
// refresh never waits on an unreachable or slow AWS endpoint.
const bedrockListTimeout = 15 * time.Second

// bedrockListCacheTTL is how long a listing is reused. The model selectors
// list models on every open; the foundation model catalogue changes rarely.
const bedrockListCacheTTL = 10 * time.Minute

var bedrockListCache struct {
	sync.Mutex
	key     string
	at      time.Time
	entries []FetchedModel
}

// bedrockMaxProfilePages bounds ListInferenceProfiles pagination.
const bedrockMaxProfilePages = 10

// bedrockNonChatRE matches foundation models that report TEXT output but are
// not chat models Converse can drive (speech, embeddings, rerankers, video
// understanding, image generation).
var bedrockNonChatRE = regexp.MustCompile(`(?i)(sonic|embed|rerank|pegasus|marengo|canvas|reel|titan-image|stability\.|guard)`)

// FetchBedrockModels lists the text models callable from the configured
// region: ACTIVE foundation models with TEXT output and streaming support
// that can run on demand, either directly (ON_DEMAND) or through a
// system-defined cross-region inference profile.
//
// Claude models keep their base ID ("anthropic.claude-…"): the provider adds
// the inference profile prefix that fits the region at request time. Other
// models that are only reachable through a profile are listed under the
// profile ID ("us.amazon.nova-2-lite-v1:0"), preferring a geographic profile
// (data stays in the geography) over a global one.
//
// apiKey is an optional Bedrock API key (BedrockAPIKey); otherwise the AWS
// credential chain is used. Results are cached for bedrockListCacheTTL.
func FetchBedrockModels(ctx context.Context, apiKey string) ([]FetchedModel, error) {
	keySum := sha256.Sum256([]byte(BedrockAPIKey(apiKey)))
	cacheKey := os.Getenv("AWS_REGION") + "|" + os.Getenv("AWS_PROFILE") + "|" + hex.EncodeToString(keySum[:8])
	bedrockListCache.Lock()
	if bedrockListCache.key == cacheKey && time.Since(bedrockListCache.at) < bedrockListCacheTTL {
		out := append([]FetchedModel(nil), bedrockListCache.entries...)
		bedrockListCache.Unlock()
		return out, nil
	}
	bedrockListCache.Unlock()

	ctx, cancel := context.WithTimeout(ctx, bedrockListTimeout)
	defer cancel()

	client, _, err := newBedrockControlClient(ctx, apiKey)
	if err != nil {
		return nil, fmt.Errorf("bedrock: load AWS config: %w", err)
	}
	entries, err := listBedrockModels(ctx, client)
	if err != nil {
		if !bedrockAccessDenied(err) {
			return nil, err
		}
		// Least-privilege IAM often grants bedrock:InvokeModel* but not
		// bedrock:ListFoundationModels. That is permanent, not transient:
		// serve the curated catalogue so the account still lists models.
		entries = bedrockStaticFetched()
	}

	bedrockListCache.Lock()
	bedrockListCache.key = cacheKey
	bedrockListCache.at = time.Now()
	bedrockListCache.entries = append([]FetchedModel(nil), entries...)
	bedrockListCache.Unlock()
	return entries, nil
}

// resetBedrockListCache drops the cached listing (tests).
func resetBedrockListCache() {
	bedrockListCache.Lock()
	bedrockListCache.key = ""
	bedrockListCache.entries = nil
	bedrockListCache.Unlock()
}

func listBedrockModels(ctx context.Context, client bedrockControlAPI) ([]FetchedModel, error) {
	fm, err := client.ListFoundationModels(ctx, &bedrock.ListFoundationModelsInput{
		ByOutputModality: bedrocktypes.ModelModalityText,
	})
	if err != nil {
		return nil, fmt.Errorf("bedrock: ListFoundationModels: %w", err)
	}

	// Profiles are optional: without them (no permission, old partition) the
	// on-demand models are still listed.
	profiles, perr := listBedrockProfiles(ctx, client)
	if perr != nil {
		profiles = nil
	}

	var out []FetchedModel
	seen := map[string]bool{}
	for _, s := range fm.ModelSummaries {
		id := aws.ToString(s.ModelId)
		if id == "" || seen[id] || !bedrockListable(s) {
			continue
		}
		onDemand, viaProfile := bedrockInferenceSupport(s)
		apiID := id
		switch {
		case strings.HasPrefix(id, "anthropic."):
			// The provider prefixes Claude IDs itself (bedrock.go).
			if !onDemand && !viaProfile {
				continue
			}
		case onDemand:
		case viaProfile:
			p := bedrockPickProfile(profiles[id])
			if p == "" {
				continue
			}
			apiID = p
		default:
			continue
		}
		seen[id] = true
		out = append(out, bedrockFetchedModel(ctx, s, apiID))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// bedrockListable reports whether a foundation model summary is an active,
// streaming chat model.
func bedrockListable(s bedrocktypes.FoundationModelSummary) bool {
	if s.ModelLifecycle != nil && s.ModelLifecycle.Status != "" &&
		s.ModelLifecycle.Status != bedrocktypes.FoundationModelLifecycleStatusActive {
		return false
	}
	if s.ResponseStreamingSupported != nil && !*s.ResponseStreamingSupported {
		return false
	}
	textOut := false
	for _, m := range s.OutputModalities {
		if m == bedrocktypes.ModelModalityText {
			textOut = true
		}
		if m == bedrocktypes.ModelModalityEmbedding {
			return false
		}
	}
	if !textOut {
		return false
	}
	// Fine-tunable base variants ("…:0:128k") and context-size variants are
	// provisioned-throughput IDs; the plain ID covers on-demand use.
	if strings.Count(aws.ToString(s.ModelId), ":") > 1 {
		return false
	}
	return !bedrockNonChatRE.MatchString(aws.ToString(s.ModelId))
}

// bedrockInferenceSupport reports whether the model runs on demand in this
// region and whether it needs an inference profile.
func bedrockInferenceSupport(s bedrocktypes.FoundationModelSummary) (onDemand, viaProfile bool) {
	for _, t := range s.InferenceTypesSupported {
		switch strings.ToUpper(string(t)) {
		case string(bedrocktypes.InferenceTypeOnDemand):
			onDemand = true
		case "INFERENCE_PROFILE":
			viaProfile = true
		}
	}
	return onDemand, viaProfile
}

// listBedrockProfiles maps each foundation model ID to the IDs of the active
// system-defined inference profiles that route it.
func listBedrockProfiles(ctx context.Context, client bedrockControlAPI) (map[string][]string, error) {
	out := map[string][]string{}
	var token *string
	for page := 0; page < bedrockMaxProfilePages; page++ {
		resp, err := client.ListInferenceProfiles(ctx, &bedrock.ListInferenceProfilesInput{
			TypeEquals: bedrocktypes.InferenceProfileTypeSystemDefined,
			MaxResults: aws.Int32(1000),
			NextToken:  token,
		})
		if err != nil {
			return nil, err
		}
		for _, p := range resp.InferenceProfileSummaries {
			if p.Status != "" && p.Status != bedrocktypes.InferenceProfileStatusActive {
				continue
			}
			pid := aws.ToString(p.InferenceProfileId)
			if pid == "" {
				continue
			}
			for _, m := range p.Models {
				if base := bedrockModelFromARN(aws.ToString(m.ModelArn)); base != "" {
					if !containsString(out[base], pid) {
						out[base] = append(out[base], pid)
					}
				}
			}
		}
		token = resp.NextToken
		if aws.ToString(token) == "" {
			break
		}
	}
	return out, nil
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// bedrockModelFromARN extracts the model ID from a foundation model ARN
// (arn:aws:bedrock:us-east-1::foundation-model/amazon.nova-pro-v1:0).
func bedrockModelFromARN(arn string) string {
	const marker = "foundation-model/"
	if i := strings.Index(arn, marker); i >= 0 {
		return arn[i+len(marker):]
	}
	return ""
}

// bedrockPickProfile prefers a geographic profile ("us.", "eu.", "apac.", …)
// over the global one; among several, the shortest (then lexically first) ID
// wins so the choice is stable.
func bedrockPickProfile(ids []string) string {
	best := ""
	bestGlobal := ""
	for _, id := range ids {
		if strings.HasPrefix(id, "global.") {
			if bestGlobal == "" || id < bestGlobal {
				bestGlobal = id
			}
			continue
		}
		if best == "" || len(id) < len(best) || (len(id) == len(best) && id < best) {
			best = id
		}
	}
	if best != "" {
		return best
	}
	return bestGlobal
}

// bedrockStripProfilePrefix removes an inference profile prefix
// ("us.", "global.", …) from a model ID.
func bedrockStripProfilePrefix(id string) string {
	head, rest, ok := strings.Cut(id, ".")
	if !ok {
		return id
	}
	switch strings.ToLower(head) {
	case "global", "us", "eu", "apac", "jp", "au", "in", "ca", "us-gov":
		return rest
	}
	return id
}

// bedrockFamilyHints are capability hints for Bedrock model families the
// listing API does not describe (it reports modalities only).
type bedrockFamilyHint struct {
	canReason bool
	efforts   []string
}

// bedrockReasoningHints, by base model ID prefix (verified against the AWS
// model cards, 2026-12-26): gpt-oss takes reasoning_effort, Nova 2 a
// reasoningConfig with maxReasoningEffort; DeepSeek R1 always reasons.
var bedrockReasoningHints = []struct {
	prefix string
	hint   bedrockFamilyHint
}{
	{"openai.gpt-oss", bedrockFamilyHint{canReason: true, efforts: []string{"low", "medium", "high"}}},
	{"amazon.nova-2-", bedrockFamilyHint{canReason: true, efforts: []string{"low", "medium", "high"}}},
	{"deepseek.r1", bedrockFamilyHint{canReason: true}},
}

func bedrockFetchedModel(ctx context.Context, s bedrocktypes.FoundationModelSummary, apiID string) FetchedModel {
	baseID := aws.ToString(s.ModelId)
	name := strings.TrimSpace(aws.ToString(s.ModelName))
	if p := strings.TrimSpace(aws.ToString(s.ProviderName)); p != "" && name != "" && !strings.HasPrefix(strings.ToLower(name), strings.ToLower(p)) {
		name = p + " " + name
	}
	if name == "" {
		name = baseID
	}
	if apiID != baseID {
		name += " (" + strings.SplitN(apiID, ".", 2)[0] + ")"
	}
	f := FetchedModel{ID: apiID, Name: name}
	for _, m := range s.InputModalities {
		if m == bedrocktypes.ModelModalityImage {
			f.SupportsAttachments = true
		}
	}
	for _, h := range bedrockReasoningHints {
		if strings.HasPrefix(baseID, h.prefix) {
			f.CanReason = h.hint.canReason
			if len(h.hint.efforts) > 0 {
				f.SupportsReasoningEffort = true
				f.ReasoningEfforts = append([]string(nil), h.hint.efforts...)
			}
		}
	}
	// models.dev knows the window and output cap of most Bedrock models, but
	// keyed by base ID: a profile ID would miss it in the registry's own
	// enrichment, so look it up here with the prefix removed.
	if entry, ok := ModelsDevMetadata(ctx, ProviderBedrock, apiID); ok {
		f.ContextWindow, f.MaxOutputTokens = entry.Limit.Context, entry.Limit.Output
	} else if entry, ok := ModelsDevMetadata(ctx, ProviderBedrock, bedrockStripProfilePrefix(apiID)); ok {
		f.ContextWindow, f.MaxOutputTokens = entry.Limit.Context, entry.Limit.Output
	}
	return f
}

// BedrockBaseModelID returns the foundation model ID behind a Bedrock model
// reference: an inference profile ID ("us.amazon.nova-pro-v1:0"), a profile
// or foundation-model ARN, or a base ID (returned as is).
func BedrockBaseModelID(id string) string {
	id = strings.TrimSpace(id)
	if strings.HasPrefix(id, "arn:") {
		if i := strings.LastIndex(id, "/"); i >= 0 {
			id = id[i+1:]
		}
	}
	return bedrockStripProfilePrefix(id)
}

// BedrockHasProfilePrefix reports whether id is already an inference profile
// ID (any model family) or an ARN.
func BedrockHasProfilePrefix(id string) bool {
	id = strings.TrimSpace(id)
	return strings.HasPrefix(id, "arn:") || bedrockStripProfilePrefix(id) != id
}

// bedrockAccessDenied reports whether err is an authorization failure.
func bedrockAccessDenied(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "AccessDeniedException", "UnauthorizedOperation", "UnrecognizedClientException":
			return true
		}
	}
	return false
}

// bedrockStaticFetched returns the curated catalogue as listing entries.
func bedrockStaticFetched() []FetchedModel {
	out := make([]FetchedModel, 0, len(bedrockCatalogue))
	for _, e := range bedrockCatalogue {
		m := BedrockModels[e.id]
		out = append(out, FetchedModel{
			ID:                  m.APIModel,
			Name:                m.Name,
			ContextWindow:       m.ContextWindow,
			MaxOutputTokens:     m.DefaultMaxTokens,
			CanReason:           m.CanReason,
			SupportsAttachments: m.SupportsAttachments,
		})
	}
	return out
}
