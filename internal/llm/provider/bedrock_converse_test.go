package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	brtypes "github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/tools"
	"github.com/digiogithub/pando/internal/message"
)

// fakeBedrockStream replays canned ConverseStream events, then Err().
type fakeBedrockStream struct {
	events []brtypes.ConverseStreamOutput
	err    error
}

func (s *fakeBedrockStream) Events() <-chan brtypes.ConverseStreamOutput {
	ch := make(chan brtypes.ConverseStreamOutput, len(s.events))
	for _, e := range s.events {
		ch <- e
	}
	close(ch)
	return ch
}
func (s *fakeBedrockStream) Close() error { return nil }
func (s *fakeBedrockStream) Err() error   { return s.err }

// fakeBedrockRuntime answers each call with the next scripted result and
// records the requests.
type fakeBedrockRuntime struct {
	mu        sync.Mutex
	streams   []func() (bedrockEventStream, error)
	converses []func() (*bedrockruntime.ConverseOutput, error)
	streamIn  []*bedrockruntime.ConverseStreamInput
	convIn    []*bedrockruntime.ConverseInput
}

func (f *fakeBedrockRuntime) Converse(_ context.Context, in *bedrockruntime.ConverseInput) (*bedrockruntime.ConverseOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.convIn = append(f.convIn, in)
	next := f.converses[0]
	if len(f.converses) > 1 {
		f.converses = f.converses[1:]
	}
	return next()
}

func (f *fakeBedrockRuntime) ConverseStream(_ context.Context, in *bedrockruntime.ConverseStreamInput) (bedrockEventStream, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.streamIn = append(f.streamIn, in)
	next := f.streams[0]
	if len(f.streams) > 1 {
		f.streams = f.streams[1:]
	}
	return next()
}

func newTestConverseClient(t *testing.T, apiModel string, api bedrockRuntimeAPI, bopts ...BedrockOption) *bedrockConverseClient {
	t.Helper()
	o := bedrockOptions{runtime: api}
	for _, fn := range bopts {
		fn(&o)
	}
	c, err := newBedrockConverseClient(providerClientOptions{
		model:         models.Model{APIModel: apiModel, SupportsAttachments: true},
		maxTokens:     4096,
		systemMessage: "be brief",
		maxRetries:    3,
	}, o, "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func brUserMsg(text string) message.Message {
	return message.Message{Role: message.User, Parts: []message.ContentPart{message.TextContent{Text: text}}}
}

func idx(i int32) *int32 { return aws.Int32(i) }

func toolStreamEvents() []brtypes.ConverseStreamOutput {
	return []brtypes.ConverseStreamOutput{
		&brtypes.ConverseStreamOutputMemberMessageStart{Value: brtypes.MessageStartEvent{Role: brtypes.ConversationRoleAssistant}},
		&brtypes.ConverseStreamOutputMemberContentBlockDelta{Value: brtypes.ContentBlockDeltaEvent{
			ContentBlockIndex: idx(0),
			Delta:             &brtypes.ContentBlockDeltaMemberReasoningContent{Value: &brtypes.ReasoningContentBlockDeltaMemberText{Value: "plan"}},
		}},
		&brtypes.ConverseStreamOutputMemberContentBlockDelta{Value: brtypes.ContentBlockDeltaEvent{
			ContentBlockIndex: idx(1), Delta: &brtypes.ContentBlockDeltaMemberText{Value: "Listing "},
		}},
		&brtypes.ConverseStreamOutputMemberContentBlockDelta{Value: brtypes.ContentBlockDeltaEvent{
			ContentBlockIndex: idx(1), Delta: &brtypes.ContentBlockDeltaMemberText{Value: "files."},
		}},
		&brtypes.ConverseStreamOutputMemberContentBlockStop{Value: brtypes.ContentBlockStopEvent{ContentBlockIndex: idx(1)}},
		&brtypes.ConverseStreamOutputMemberContentBlockStart{Value: brtypes.ContentBlockStartEvent{
			ContentBlockIndex: idx(2),
			Start:             &brtypes.ContentBlockStartMemberToolUse{Value: brtypes.ToolUseBlockStart{ToolUseId: aws.String("t1"), Name: aws.String("ls")}},
		}},
		&brtypes.ConverseStreamOutputMemberContentBlockDelta{Value: brtypes.ContentBlockDeltaEvent{
			ContentBlockIndex: idx(2), Delta: &brtypes.ContentBlockDeltaMemberToolUse{Value: brtypes.ToolUseBlockDelta{Input: aws.String(`{"path":`)}},
		}},
		&brtypes.ConverseStreamOutputMemberContentBlockDelta{Value: brtypes.ContentBlockDeltaEvent{
			ContentBlockIndex: idx(2), Delta: &brtypes.ContentBlockDeltaMemberToolUse{Value: brtypes.ToolUseBlockDelta{Input: aws.String(`"."}`)}},
		}},
		&brtypes.ConverseStreamOutputMemberContentBlockStop{Value: brtypes.ContentBlockStopEvent{ContentBlockIndex: idx(2)}},
		&brtypes.ConverseStreamOutputMemberMessageStop{Value: brtypes.MessageStopEvent{StopReason: brtypes.StopReasonToolUse}},
		&brtypes.ConverseStreamOutputMemberMetadata{Value: brtypes.ConverseStreamMetadataEvent{Usage: &brtypes.TokenUsage{
			InputTokens: aws.Int32(10), OutputTokens: aws.Int32(20), TotalTokens: aws.Int32(1530),
			CacheReadInputTokens: aws.Int32(1000), CacheWriteInputTokens: aws.Int32(500),
		}}},
	}
}

func TestBedrockConverseStreamToolUse(t *testing.T) {
	api := &fakeBedrockRuntime{streams: []func() (bedrockEventStream, error){
		func() (bedrockEventStream, error) { return &fakeBedrockStream{events: toolStreamEvents()}, nil },
	}}
	c := newTestConverseClient(t, "amazon.nova-pro-v1:0", api)

	var starts, deltas, stops int
	var content, thinking string
	var final *ProviderResponse
	for ev := range c.stream(context.Background(), []message.Message{brUserMsg("ls")}, []tools.BaseTool{fakeTool{}}) {
		switch ev.Type {
		case EventToolUseStart:
			starts++
			if ev.ToolCall.ID != "t1" || ev.ToolCall.Name != "ls" {
				t.Fatalf("bad start %+v", ev.ToolCall)
			}
		case EventToolUseDelta:
			deltas++
		case EventToolUseStop:
			stops++
		case EventContentDelta:
			content += ev.Content
		case EventThinkingDelta:
			thinking += ev.Thinking
		case EventComplete:
			final = ev.Response
		case EventError:
			t.Fatalf("unexpected error: %v", ev.Error)
		}
	}
	if starts != 1 || deltas != 2 || stops != 1 {
		t.Fatalf("tool events start=%d delta=%d stop=%d", starts, deltas, stops)
	}
	if content != "Listing files." || thinking != "plan" {
		t.Fatalf("content %q thinking %q", content, thinking)
	}
	if final == nil || final.FinishReason != message.FinishReasonToolUse || len(final.ToolCalls) != 1 {
		t.Fatalf("final %+v", final)
	}
	if final.ToolCalls[0].Input != `{"path":"."}` {
		t.Fatalf("tool input %q", final.ToolCalls[0].Input)
	}
	u := final.Usage
	if u.InputTokens != 10 || u.OutputTokens != 20 || u.CacheReadTokens != 1000 || u.CacheCreationTokens != 500 {
		t.Fatalf("usage %+v", u)
	}

	// Nova Pro caches: system checkpoint plus one at the end of the last user turn.
	in := api.streamIn[0]
	if _, ok := in.System[len(in.System)-1].(*brtypes.SystemContentBlockMemberCachePoint); !ok {
		t.Fatalf("missing system cache point: %#v", in.System)
	}
	last := in.Messages[len(in.Messages)-1].Content
	if _, ok := last[len(last)-1].(*brtypes.ContentBlockMemberCachePoint); !ok {
		t.Fatalf("missing message cache point")
	}
	if in.ToolConfig == nil || len(in.ToolConfig.Tools) != 1 {
		t.Fatalf("tool config %+v", in.ToolConfig)
	}
}

func TestBedrockConverseRetriesThrottlingBeforeOutput(t *testing.T) {
	api := &fakeBedrockRuntime{streams: []func() (bedrockEventStream, error){
		func() (bedrockEventStream, error) {
			return nil, &brtypes.ThrottlingException{Message: aws.String("slow down")}
		},
		func() (bedrockEventStream, error) {
			return &fakeBedrockStream{events: []brtypes.ConverseStreamOutput{
				&brtypes.ConverseStreamOutputMemberContentBlockDelta{Value: brtypes.ContentBlockDeltaEvent{ContentBlockIndex: idx(0), Delta: &brtypes.ContentBlockDeltaMemberText{Value: "ok"}}},
				&brtypes.ConverseStreamOutputMemberMessageStop{Value: brtypes.MessageStopEvent{StopReason: brtypes.StopReasonEndTurn}},
			}}, nil
		},
	}}
	c := newTestConverseClient(t, "meta.llama3-3-70b-instruct-v1:0", api)
	content, _, final, err := collect(t, c.stream(context.Background(), []message.Message{brUserMsg("hi")}, nil))
	if err != nil || content != "ok" || final == nil || final.FinishReason != message.FinishReasonEndTurn {
		t.Fatalf("content %q final %+v err %v", content, final, err)
	}
	if len(api.streamIn) != 2 {
		t.Fatalf("calls = %d, want 2", len(api.streamIn))
	}
	// Llama has no explicit prompt caching: no cache points.
	for _, b := range api.streamIn[0].System {
		if _, ok := b.(*brtypes.SystemContentBlockMemberCachePoint); ok {
			t.Fatal("cache point sent to a model without explicit caching")
		}
	}
}

func TestBedrockConverseNoRetryAfterDeltas(t *testing.T) {
	api := &fakeBedrockRuntime{streams: []func() (bedrockEventStream, error){
		func() (bedrockEventStream, error) {
			return &fakeBedrockStream{
				events: []brtypes.ConverseStreamOutput{
					&brtypes.ConverseStreamOutputMemberContentBlockDelta{Value: brtypes.ContentBlockDeltaEvent{ContentBlockIndex: idx(0), Delta: &brtypes.ContentBlockDeltaMemberText{Value: "partial"}}},
				},
				err: &brtypes.ModelStreamErrorException{Message: aws.String("boom")},
			}, nil
		},
	}}
	c := newTestConverseClient(t, "mistral.mistral-large-2407-v1:0", api)
	_, _, _, err := collect(t, c.stream(context.Background(), []message.Message{brUserMsg("hi")}, nil))
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
	if len(api.streamIn) != 1 {
		t.Fatalf("retried after deltas: %d calls", len(api.streamIn))
	}
}

func TestBedrockConverseSwitchesToInferenceProfile(t *testing.T) {
	t.Setenv(bedrockInferenceProfileEnv, "")
	api := &fakeBedrockRuntime{converses: []func() (*bedrockruntime.ConverseOutput, error){
		func() (*bedrockruntime.ConverseOutput, error) {
			return nil, &brtypes.ValidationException{Message: aws.String("Invocation of model ID amazon.nova-2-lite-v1:0 with on-demand throughput isn't supported. Retry your request with the ID or ARN of an inference profile that contains this model.")}
		},
		func() (*bedrockruntime.ConverseOutput, error) {
			return &bedrockruntime.ConverseOutput{
				Output: &brtypes.ConverseOutputMemberMessage{Value: brtypes.Message{Role: brtypes.ConversationRoleAssistant, Content: []brtypes.ContentBlock{
					&brtypes.ContentBlockMemberReasoningContent{Value: &brtypes.ReasoningContentBlockMemberReasoningText{Value: brtypes.ReasoningTextBlock{Text: aws.String(bedrockRedacted)}}},
					&brtypes.ContentBlockMemberText{Value: "done"},
				}}},
				StopReason: brtypes.StopReasonEndTurn,
				Usage:      &brtypes.TokenUsage{InputTokens: aws.Int32(3), OutputTokens: aws.Int32(4)},
			}, nil
		},
	}}
	c := newTestConverseClient(t, "amazon.nova-2-lite-v1:0", api)
	resp, err := c.send(context.Background(), []message.Message{brUserMsg("hi")}, nil)
	if err != nil || resp.Content != "done" {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	if got := aws.ToString(api.convIn[1].ModelId); got != "us.amazon.nova-2-lite-v1:0" {
		t.Fatalf("retry model = %s", got)
	}
}

func TestBedrockConverseDropsUnsupportedTools(t *testing.T) {
	ok := func() (*bedrockruntime.ConverseOutput, error) {
		return &bedrockruntime.ConverseOutput{
			Output:     &brtypes.ConverseOutputMemberMessage{Value: brtypes.Message{Content: []brtypes.ContentBlock{&brtypes.ContentBlockMemberText{Value: "<think>hmm</think>answer"}}}},
			StopReason: brtypes.StopReasonEndTurn,
		}, nil
	}
	api := &fakeBedrockRuntime{converses: []func() (*bedrockruntime.ConverseOutput, error){
		func() (*bedrockruntime.ConverseOutput, error) {
			return nil, &brtypes.ValidationException{Message: aws.String("This model doesn't support tool use.")}
		},
		ok,
	}}
	c := newTestConverseClient(t, "deepseek.r1-v1:0", api)
	history := []message.Message{
		brUserMsg("list"),
		{Role: message.Assistant, Parts: []message.ContentPart{message.ToolCall{ID: "t1", Name: "ls", Input: `{"path":"."}`, Finished: true}}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "t1", Name: "ls", Content: "a.go"}}},
		brUserMsg("thanks"),
	}
	resp, err := c.send(context.Background(), history, []tools.BaseTool{fakeTool{}})
	if err != nil || resp.Content != "answer" {
		t.Fatalf("resp %+v err %v", resp, err)
	}
	second := api.convIn[1]
	if second.ToolConfig != nil {
		t.Fatal("tools still sent after the model refused them")
	}
	// Tool blocks are flattened to text; roles still alternate.
	for i, m := range second.Messages {
		for _, b := range m.Content {
			switch b.(type) {
			case *brtypes.ContentBlockMemberToolUse, *brtypes.ContentBlockMemberToolResult:
				t.Fatalf("message %d still has tool blocks", i)
			}
		}
		if i > 0 && second.Messages[i-1].Role == m.Role {
			t.Fatalf("roles do not alternate at %d", i)
		}
	}
}

func TestBedrockConvertMessagesMergesAndSkipsBlank(t *testing.T) {
	history := []message.Message{
		brUserMsg("   "),
		{Role: message.Assistant, Parts: []message.ContentPart{message.TextContent{Text: "hello"}, message.ToolCall{ID: "t1", Name: "ls", Input: `not json`}}},
		{Role: message.Tool, Parts: []message.ContentPart{message.ToolResult{ToolCallID: "t1", Name: "ls", Content: "", IsError: true}}},
		brUserMsg("next"),
	}
	out := bedrockConvertMessages(history, true, false)
	if len(out) != 3 || out[0].Role != brtypes.ConversationRoleUser || out[2].Role != brtypes.ConversationRoleUser {
		t.Fatalf("messages %+v", out)
	}
	tr, ok := out[2].Content[0].(*brtypes.ContentBlockMemberToolResult)
	if !ok {
		t.Fatalf("first block of merged user turn = %T", out[2].Content[0])
	}
	if txt := tr.Value.Content[0].(*brtypes.ToolResultContentBlockMemberText).Value; !strings.HasPrefix(txt, "Error:") {
		t.Fatalf("error result text %q", txt)
	}
	use := out[1].Content[1].(*brtypes.ContentBlockMemberToolUse)
	if got := bedrockDocumentJSON(use.Value.Input); got != "{}" {
		t.Fatalf("unparseable args replayed as %s", got)
	}
}

func TestBedrockReasoningFields(t *testing.T) {
	f, omit := bedrockReasoningFields("openai.gpt-oss-120b-1:0", "xhigh")
	if f["reasoning_effort"] != "high" || omit {
		t.Fatalf("gpt-oss %v %v", f, omit)
	}
	f, omit = bedrockReasoningFields("us.amazon.nova-2-lite-v1:0", "high")
	rc := f["reasoningConfig"].(map[string]any)
	if rc["type"] != "enabled" || rc["maxReasoningEffort"] != "high" || !omit {
		t.Fatalf("nova 2 %v %v", f, omit)
	}
	if f, _ := bedrockReasoningFields("amazon.nova-2-lite-v1:0", "none"); f["reasoningConfig"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("nova 2 off %v", f)
	}
	if f, _ := bedrockReasoningFields("meta.llama4-maverick-17b-instruct-v1:0", "high"); f != nil {
		t.Fatalf("llama got %v", f)
	}
	if f, _ := bedrockReasoningFields("openai.gpt-oss-20b-1:0", ""); f != nil {
		t.Fatalf("empty effort got %v", f)
	}

	c := newTestConverseClient(t, "amazon.nova-2-lite-v1:0", &fakeBedrockRuntime{}, WithBedrockReasoningEffort("high"))
	req := c.buildRequest([]message.Message{brUserMsg("x")}, nil, true)
	if req.inference != nil || req.additional == nil {
		t.Fatalf("nova 2 high must drop inferenceConfig: %+v", req)
	}
}

func TestBedrockStopReasons(t *testing.T) {
	cases := map[brtypes.StopReason]message.FinishReason{
		brtypes.StopReasonEndTurn:                    message.FinishReasonEndTurn,
		brtypes.StopReasonStopSequence:               message.FinishReasonEndTurn,
		brtypes.StopReasonToolUse:                    message.FinishReasonToolUse,
		brtypes.StopReasonMaxTokens:                  message.FinishReasonMaxTokens,
		brtypes.StopReasonGuardrailIntervened:        message.FinishReasonRefusal,
		brtypes.StopReasonContentFiltered:            message.FinishReasonRefusal,
		brtypes.StopReasonMalformedToolUse:           message.FinishReasonError,
		brtypes.StopReasonModelContextWindowExceeded: message.FinishReasonContextExceeded,
	}
	for in, want := range cases {
		if got, _ := bedrockStopReason(in); got != want {
			t.Errorf("%s -> %s, want %s", in, got, want)
		}
	}
}

func TestBedrockConverseCacheSupport(t *testing.T) {
	yes := []string{"amazon.nova-pro-v1:0", "us.amazon.nova-lite-v1:0", "amazon.nova-micro-v1:0", "global.amazon.nova-2-lite-v1:0"}
	no := []string{"amazon.nova-premier-v1:0", "openai.gpt-oss-120b-1:0", "deepseek.r1-v1:0", "meta.llama3-3-70b-instruct-v1:0"}
	for _, id := range yes {
		if !bedrockConverseSupportsCache(id) {
			t.Errorf("%s should cache", id)
		}
	}
	for _, id := range no {
		if bedrockConverseSupportsCache(id) {
			t.Errorf("%s should not cache", id)
		}
	}
}

// TestBedrockConverseHTTP drives the real SDK client against an httptest
// server: it checks the wire shape of the request (tools, cache points,
// additional fields) and the bearer auth used for Bedrock API keys.
func TestBedrockConverseHTTP(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", "")

	var gotPath, gotAuth string
	var body map[string]any
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"text":"hi"},{"toolUse":{"toolUseId":"t9","name":"ls","input":{"path":"/"}}}]}},"stopReason":"tool_use","usage":{"inputTokens":5,"outputTokens":6,"totalTokens":11,"cacheReadInputTokens":2}}`)
	}))
	defer srv.Close()

	c, err := newBedrockConverseClient(providerClientOptions{
		apiKey:        "my-bedrock-key",
		model:         models.Model{APIModel: "openai.gpt-oss-120b-1:0"},
		maxTokens:     1000,
		systemMessage: "sys",
	}, bedrockOptions{baseURL: srv.URL, reasoningEffort: "medium", httpClient: srv.Client()}, "us-west-2")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.send(context.Background(), []message.Message{brUserMsg("hello")}, []tools.BaseTool{fakeTool{}})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/model/openai.gpt-oss-120b-1:0/converse" {
		t.Fatalf("path %s", gotPath)
	}
	if gotAuth != "Bearer my-bedrock-key" {
		t.Fatalf("auth %q", gotAuth)
	}
	if amf, _ := body["additionalModelRequestFields"].(map[string]any); amf["reasoning_effort"] != "medium" {
		t.Fatalf("additional fields %v", body["additionalModelRequestFields"])
	}
	tc := body["toolConfig"].(map[string]any)["tools"].([]any)[0].(map[string]any)["toolSpec"].(map[string]any)
	if tc["name"] != "ls" || tc["inputSchema"].(map[string]any)["json"].(map[string]any)["type"] != "object" {
		t.Fatalf("tool spec %v", tc)
	}
	if strings.Contains(brJSON(body), "cachePoint") {
		t.Fatal("gpt-oss got a cache point")
	}
	if resp.Content != "hi" || len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Input != `{"path":"/"}` || resp.Usage.CacheReadTokens != 2 {
		t.Fatalf("resp %+v", resp)
	}
	if resp.FinishReason != message.FinishReasonToolUse {
		t.Fatalf("finish %s", resp.FinishReason)
	}

	// Without an API key (or with the credentials sentinel) requests are
	// SigV4-signed with the default credential chain.
	c2, err := newBedrockConverseClient(providerClientOptions{
		apiKey: models.BedrockCredentialsSentinel,
		model:  models.Model{APIModel: "openai.gpt-oss-120b-1:0"},
	}, bedrockOptions{baseURL: srv.URL, httpClient: srv.Client()}, "us-west-2")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.send(context.Background(), []message.Message{brUserMsg("hello")}, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256") || !strings.Contains(gotAuth, "AKIDTEST") {
		t.Fatalf("sigv4 auth %q", gotAuth)
	}
}

func brJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestNewBedrockClientRoutesNonClaudeToConverse(t *testing.T) {
	t.Setenv("AWS_REGION", "eu-west-1")
	c := newBedrockClient(providerClientOptions{
		model:          models.Model{APIModel: "mistral.mistral-large-2407-v1:0"},
		bedrockOptions: []BedrockOption{withBedrockRuntime(&fakeBedrockRuntime{})},
	}).(*bedrockClient)
	cc, ok := c.childProvider.(*bedrockConverseClient)
	if !ok {
		t.Fatalf("child = %T", c.childProvider)
	}
	if cc.modelID != "mistral.mistral-large-2407-v1:0" {
		t.Fatalf("non-Claude ID must be sent as configured, got %s", cc.modelID)
	}
	claude := newBedrockClient(providerClientOptions{model: models.Model{APIModel: "anthropic.claude-sonnet-5-5"}}).(*bedrockClient)
	if _, ok := claude.childProvider.(*anthropicClient); !ok {
		t.Fatalf("Claude child = %T", claude.childProvider)
	}
}
