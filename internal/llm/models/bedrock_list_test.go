package models

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrock"
	bt "github.com/aws/aws-sdk-go-v2/service/bedrock/types"
)

type fakeBedrockControl struct {
	models       []bt.FoundationModelSummary
	profiles     [][]bt.InferenceProfileSummary // pages
	profileErr   error
	modelsCalls  int
	profileCalls int
}

func (f *fakeBedrockControl) ListFoundationModels(_ context.Context, in *bedrock.ListFoundationModelsInput, _ ...func(*bedrock.Options)) (*bedrock.ListFoundationModelsOutput, error) {
	f.modelsCalls++
	if in.ByOutputModality != bt.ModelModalityText {
		return nil, errors.New("listing must filter on TEXT output")
	}
	return &bedrock.ListFoundationModelsOutput{ModelSummaries: f.models}, nil
}

func (f *fakeBedrockControl) ListInferenceProfiles(_ context.Context, in *bedrock.ListInferenceProfilesInput, _ ...func(*bedrock.Options)) (*bedrock.ListInferenceProfilesOutput, error) {
	f.profileCalls++
	if f.profileErr != nil {
		return nil, f.profileErr
	}
	page := 0
	if in.NextToken != nil {
		page = 1
	}
	out := &bedrock.ListInferenceProfilesOutput{InferenceProfileSummaries: f.profiles[page]}
	if page == 0 && len(f.profiles) > 1 {
		out.NextToken = aws.String("p2")
	}
	return out, nil
}

func fm(id, provider, name string, types []bt.InferenceType, in ...bt.ModelModality) bt.FoundationModelSummary {
	if len(in) == 0 {
		in = []bt.ModelModality{bt.ModelModalityText}
	}
	return bt.FoundationModelSummary{
		ModelId:                    aws.String(id),
		ProviderName:               aws.String(provider),
		ModelName:                  aws.String(name),
		InferenceTypesSupported:    types,
		InputModalities:            in,
		OutputModalities:           []bt.ModelModality{bt.ModelModalityText},
		ResponseStreamingSupported: aws.Bool(true),
		ModelLifecycle:             &bt.FoundationModelLifecycle{Status: bt.FoundationModelLifecycleStatusActive},
	}
}

func profile(id string, modelIDs ...string) bt.InferenceProfileSummary {
	p := bt.InferenceProfileSummary{InferenceProfileId: aws.String(id), Status: bt.InferenceProfileStatusActive, Type: bt.InferenceProfileTypeSystemDefined}
	for _, m := range modelIDs {
		p.Models = append(p.Models, bt.InferenceProfileModel{ModelArn: aws.String("arn:aws:bedrock:us-east-1::foundation-model/" + m)})
	}
	return p
}

func withFakeBedrockControl(t *testing.T, f *fakeBedrockControl) {
	t.Helper()
	prev := newBedrockControlClient
	newBedrockControlClient = func(context.Context, string) (bedrockControlAPI, string, error) {
		return f, "us-east-1", nil
	}
	resetBedrockListCache()
	t.Cleanup(func() {
		newBedrockControlClient = prev
		resetBedrockListCache()
	})
}

func TestFetchBedrockModels(t *testing.T) {
	onDemand := []bt.InferenceType{bt.InferenceTypeOnDemand}
	profileOnly := []bt.InferenceType{"INFERENCE_PROFILE"}
	legacy := fm("meta.llama2-70b-chat-v1", "Meta", "Llama 2", onDemand)
	legacy.ModelLifecycle.Status = bt.FoundationModelLifecycleStatusLegacy
	noStream := fm("cohere.command-text-v14", "Cohere", "Command", onDemand)
	noStream.ResponseStreamingSupported = aws.Bool(false)

	f := &fakeBedrockControl{
		models: []bt.FoundationModelSummary{
			fm("openai.gpt-oss-120b-1:0", "OpenAI", "gpt-oss-120b", onDemand),
			fm("amazon.nova-pro-v1:0", "Amazon", "Nova Pro", append(onDemand, "INFERENCE_PROFILE"), bt.ModelModalityText, bt.ModelModalityImage),
			fm("amazon.nova-2-lite-v1:0", "Amazon", "Nova 2 Lite", profileOnly, bt.ModelModalityText, bt.ModelModalityImage),
			fm("deepseek.r1-v1:0", "DeepSeek", "DeepSeek-R1", profileOnly),
			fm("anthropic.claude-sonnet-5-5", "Anthropic", "Claude Sonnet 5.5", profileOnly),
			fm("meta.llama3-1-8b-instruct-v1:0", "Meta", "Llama 3.1 8B", profileOnly), // no profile listed
			fm("amazon.nova-sonic-v1:0", "Amazon", "Nova Sonic", onDemand),
			fm("amazon.nova-pro-v1:0:300k", "Amazon", "Nova Pro", []bt.InferenceType{bt.InferenceTypeProvisioned}),
			legacy,
			noStream,
		},
		profiles: [][]bt.InferenceProfileSummary{
			{profile("global.amazon.nova-2-lite-v1:0", "amazon.nova-2-lite-v1:0"), profile("us.amazon.nova-2-lite-v1:0", "amazon.nova-2-lite-v1:0")},
			{profile("us.deepseek.r1-v1:0", "deepseek.r1-v1:0"), profile("us.anthropic.claude-sonnet-5-5", "anthropic.claude-sonnet-5-5")},
		},
	}
	withFakeBedrockControl(t, f)

	got, err := FetchBedrockModels(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]FetchedModel{}
	for _, m := range got {
		byID[m.ID] = m
	}
	want := []string{"openai.gpt-oss-120b-1:0", "amazon.nova-pro-v1:0", "us.amazon.nova-2-lite-v1:0", "us.deepseek.r1-v1:0", "anthropic.claude-sonnet-5-5"}
	if len(got) != len(want) {
		t.Fatalf("got %d models: %+v", len(got), got)
	}
	for _, id := range want {
		if _, ok := byID[id]; !ok {
			t.Errorf("missing %s", id)
		}
	}
	if m := byID["us.amazon.nova-2-lite-v1:0"]; !m.SupportsAttachments || !m.CanReason || len(m.ReasoningEfforts) != 3 {
		t.Errorf("nova 2 lite metadata %+v", m)
	}
	if m := byID["openai.gpt-oss-120b-1:0"]; !m.SupportsReasoningEffort || m.Name != "OpenAI gpt-oss-120b" {
		t.Errorf("gpt-oss metadata %+v", m)
	}
	if !byID["us.deepseek.r1-v1:0"].CanReason {
		t.Error("deepseek r1 should reason")
	}
	if f.profileCalls != 2 {
		t.Errorf("profile pages read = %d, want 2", f.profileCalls)
	}

	// Cached: a second listing does not call AWS.
	if _, err := FetchBedrockModels(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if f.modelsCalls != 1 {
		t.Errorf("ListFoundationModels calls = %d, want 1 (cached)", f.modelsCalls)
	}
}

func TestFetchBedrockModelsWithoutProfilePermission(t *testing.T) {
	f := &fakeBedrockControl{
		models: []bt.FoundationModelSummary{
			fm("openai.gpt-oss-20b-1:0", "OpenAI", "gpt-oss-20b", []bt.InferenceType{bt.InferenceTypeOnDemand}),
			fm("deepseek.r1-v1:0", "DeepSeek", "DeepSeek-R1", []bt.InferenceType{"INFERENCE_PROFILE"}),
		},
		profileErr: errors.New("AccessDenied"),
	}
	withFakeBedrockControl(t, f)
	got, err := FetchBedrockModels(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "openai.gpt-oss-20b-1:0" {
		t.Fatalf("got %+v", got)
	}
}

type deniedControl struct{ fakeBedrockControl }

func (d *deniedControl) ListFoundationModels(context.Context, *bedrock.ListFoundationModelsInput, ...func(*bedrock.Options)) (*bedrock.ListFoundationModelsOutput, error) {
	return nil, &bt.AccessDeniedException{Message: aws.String("not authorized to perform bedrock:ListFoundationModels")}
}

func TestFetchBedrockModelsAccessDeniedFallsBackToCatalogue(t *testing.T) {
	prev := newBedrockControlClient
	newBedrockControlClient = func(context.Context, string) (bedrockControlAPI, string, error) {
		return &deniedControl{}, "us-east-1", nil
	}
	resetBedrockListCache()
	t.Cleanup(func() { newBedrockControlClient = prev; resetBedrockListCache() })

	got, err := FetchBedrockModels(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(BedrockModels) {
		t.Fatalf("fallback listed %d, want %d", len(got), len(BedrockModels))
	}
}

func TestBedrockModelIDHelpers(t *testing.T) {
	cases := map[string]string{
		"us.amazon.nova-pro-v1:0":   "amazon.nova-pro-v1:0",
		"global.anthropic.claude-x": "anthropic.claude-x",
		"amazon.nova-pro-v1:0":      "amazon.nova-pro-v1:0",
		"arn:aws:bedrock:us-east-1:1:inference-profile/eu.meta.llama3-2-3b-instruct-v1:0": "meta.llama3-2-3b-instruct-v1:0",
	}
	for in, want := range cases {
		if got := BedrockBaseModelID(in); got != want {
			t.Errorf("BedrockBaseModelID(%s) = %s, want %s", in, got, want)
		}
	}
	if !BedrockHasProfilePrefix("apac.amazon.nova-lite-v1:0") || BedrockHasProfilePrefix("mistral.mistral-large-2407-v1:0") {
		t.Error("BedrockHasProfilePrefix")
	}
	if BedrockAPIKey(BedrockCredentialsSentinel) != "" || BedrockAPIKey(" k ") != "k" {
		t.Error("BedrockAPIKey")
	}
	if bedrockPickProfile([]string{"global.x", "us.x", "apac.x"}) != "us.x" || bedrockPickProfile([]string{"global.x"}) != "global.x" {
		t.Error("bedrockPickProfile")
	}
}

func TestBedrockStaticIDsMatchListing(t *testing.T) {
	// Listed models register as "bedrock.<APIModel>"; the curated entries use
	// the same shape so a refresh recognises them instead of duplicating.
	for id, m := range BedrockModels {
		if string(id) != "bedrock."+m.APIModel {
			t.Errorf("static id %s does not match bedrock.%s", id, m.APIModel)
		}
	}
}
