package provider

// anthropic_upstream_bedrock.go lets the LLM proxy forward Anthropic Messages
// requests to Claude on Amazon Bedrock without translating them. Bedrock's
// InvokeModel API takes the Messages body almost unchanged: the model moves to
// the URL, "stream" selects invoke-with-response-stream, anthropic_version is
// "bedrock-2023-05-31" and betas travel in the body as "anthropic_beta".
// Streaming responses arrive as AWS event-stream frames whose payloads are the
// Anthropic SSE events; DecodeBedrockStream unwraps them.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/anthropics/anthropic-sdk-go/bedrock"
	"github.com/anthropics/anthropic-sdk-go/packages/ssestream"

	"github.com/digiogithub/pando/internal/llm/models"
)

// AnthropicUpstreamBedrock is Claude served by Amazon Bedrock InvokeModel.
const AnthropicUpstreamBedrock AnthropicUpstreamKind = "bedrock"

// bedrockUpstream holds what signing a Bedrock request needs.
type bedrockUpstream struct {
	region string
	base   string
	// apiKey is a Bedrock API key (bearer token); empty means SigV4 with the
	// default AWS credential chain.
	apiKey string
}

var (
	bedrockAWSConfigMu    sync.Mutex
	bedrockAWSConfigCache = map[string]aws.Config{}
	bedrockSigner         = v4.NewSigner()
)

func bedrockAWSConfig(ctx context.Context, region string) (aws.Config, error) {
	bedrockAWSConfigMu.Lock()
	defer bedrockAWSConfigMu.Unlock()
	if cfg, ok := bedrockAWSConfigCache[region]; ok {
		return cfg, nil
	}
	cfg, err := models.LoadBedrockAWSConfig(ctx, region)
	if err != nil {
		return aws.Config{}, err
	}
	bedrockAWSConfigCache[region] = cfg
	return cfg, nil
}

// nativeBedrockUpstream resolves a Bedrock Claude model for passthrough.
func nativeBedrockUpstream(apiKey, baseURL string, model models.Model) (*AnthropicUpstream, bool) {
	apiModel := model.APIModel
	if !bedrockIsClaude(apiModel) {
		return nil, false
	}
	region := bedrockRegion()
	prefix := bedrockInferencePrefix(region, apiModel, os.Getenv(bedrockInferenceProfileEnv))
	key := models.BedrockAPIKey(apiKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("AWS_BEARER_TOKEN_BEDROCK"))
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = fmt.Sprintf("https://bedrock-runtime.%s.amazonaws.com", region)
	}
	return &AnthropicUpstream{
		Kind:     AnthropicUpstreamBedrock,
		APIModel: bedrockModelID(apiModel, prefix),
		baseURL:  base,
		bedrock:  &bedrockUpstream{region: region, base: base, apiKey: key},
	}, true
}

// bedrockBody rewrites a Messages body for InvokeModel and reports whether it
// asked for a stream.
func bedrockBody(body []byte, betas []string) ([]byte, bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, false, err
	}
	var stream bool
	if raw, ok := fields["stream"]; ok {
		_ = json.Unmarshal(raw, &stream)
	}
	delete(fields, "model")
	delete(fields, "stream")
	if _, ok := fields["anthropic_version"]; !ok {
		fields["anthropic_version"] = json.RawMessage(`"` + bedrock.DefaultVersion + `"`)
	}
	if len(betas) > 0 {
		b, _ := json.Marshal(betas)
		fields["anthropic_beta"] = b
	}
	out, err := json.Marshal(fields)
	return out, stream, err
}

// newBedrockRequest builds a signed InvokeModel request from a Messages body.
func (u *AnthropicUpstream) newBedrockRequest(ctx context.Context, body []byte, betas []string) (*http.Request, error) {
	out, stream, err := bedrockBody(body, betas)
	if err != nil {
		return nil, err
	}
	action := "invoke"
	if stream {
		action = "invoke-with-response-stream"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.bedrock.base+"/model/"+u.APIModel+"/"+action, bytes.NewReader(out))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", pandoUserAgent())
	if stream {
		req.Header.Set("Accept", "application/vnd.amazon.eventstream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	// Before signing: SigV4 covers the headers present now.
	applyDecoratedHeaders(req, RequestInfo{Provider: string(u.Kind), Model: u.APIModel})
	if u.bedrock.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+u.bedrock.apiKey)
		return req, nil
	}
	cfg, err := bedrockAWSConfig(ctx, u.bedrock.region)
	if err != nil {
		return nil, fmt.Errorf("bedrock: load AWS config: %w", err)
	}
	creds, err := cfg.Credentials.Retrieve(ctx)
	if err != nil {
		return nil, fmt.Errorf("bedrock: AWS credentials: %w", err)
	}
	sum := sha256.Sum256(out)
	if err := bedrockSigner.SignHTTP(ctx, creds, req, hex.EncodeToString(sum[:]), "bedrock", u.bedrock.region, time.Now()); err != nil {
		return nil, fmt.Errorf("bedrock: sign request: %w", err)
	}
	return req, nil
}

// IsBedrockEventStream reports whether resp carries AWS event-stream frames.
func IsBedrockEventStream(resp *http.Response) bool {
	return strings.HasPrefix(resp.Header.Get("Content-Type"), "application/vnd.amazon.eventstream")
}

// DecodeBedrockStream reads an InvokeModelWithResponseStream body and calls
// emit with each Anthropic stream event (type and JSON payload). A Bedrock
// exception frame ends the stream with an error.
func DecodeBedrockStream(resp *http.Response, emit func(eventType string, data []byte) error) error {
	dec := ssestream.NewDecoder(resp)
	if dec == nil {
		return fmt.Errorf("bedrock: no event-stream decoder")
	}
	defer dec.Close()
	var last []byte
	for dec.Next() {
		evt := dec.Event()
		// Frames other than "chunk" leave the previous event in place.
		if len(evt.Data) == 0 || (len(last) > 0 && &evt.Data[0] == &last[0]) {
			continue
		}
		last = evt.Data
		if err := emit(evt.Type, evt.Data); err != nil {
			return err
		}
	}
	if err := dec.Err(); err != nil && err != io.EOF {
		return err
	}
	return nil
}
