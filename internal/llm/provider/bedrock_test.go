package provider

import "testing"

func TestBedrockInferencePrefix(t *testing.T) {
	cases := []struct {
		region, model, override, want string
	}{
		{"us-east-1", "anthropic.claude-opus-5-5", "", "us"},
		{"ca-central-1", "anthropic.claude-sonnet-4-6", "", "us"},
		{"eu-west-1", "anthropic.claude-sonnet-5-5", "", "eu"},
		{"eu-west-1", "anthropic.claude-fable-5-2", "", "global"}, // no eu profile
		{"ap-northeast-1", "anthropic.claude-haiku-5-5", "", "jp"},
		{"ap-northeast-1", "anthropic.claude-opus-4-6-v1", "", "global"}, // no jp profile
		{"ap-southeast-2", "anthropic.claude-haiku-4-5-20251001-v1:0", "", "au"},
		{"ap-southeast-2", "anthropic.claude-opus-4-5-20251101-v1:0", "", "global"},
		{"ap-southeast-1", "anthropic.claude-sonnet-4-6", "", "global"},
		{"ap-southeast-1", "anthropic.claude-3-7-sonnet-20250219-v1:0", "", "apac"},
		{"ap-northeast-1", "anthropic.claude-3-5-haiku-20241022-v1:0", "", "apac"},
		{"sa-east-1", "anthropic.claude-opus-5-5", "", "global"},
		{"us-gov-west-1", "anthropic.claude-sonnet-4-6", "", "us-gov"},
		{"eu-west-1", "anthropic.claude-opus-5-5", "global", "global"},
		{"eu-west-1", "anthropic.claude-opus-5-5", "none", ""},
		{"eu-west-1", "anthropic.claude-opus-5-5", " EU ", "eu"},
	}
	for _, c := range cases {
		if got := bedrockInferencePrefix(c.region, c.model, c.override); got != c.want {
			t.Errorf("prefix(%s, %s, %q) = %q, want %q", c.region, c.model, c.override, got, c.want)
		}
	}
}

func TestBedrockModelIDSkipsExistingPrefix(t *testing.T) {
	cases := []struct{ id, prefix, want string }{
		{"anthropic.claude-opus-5-5", "us", "us.anthropic.claude-opus-5-5"},
		{"anthropic.claude-opus-5-5", "", "anthropic.claude-opus-5-5"},
		{"global.anthropic.claude-opus-5-5", "eu", "global.anthropic.claude-opus-5-5"},
		{"us-gov.anthropic.claude-sonnet-4-6", "us", "us-gov.anthropic.claude-sonnet-4-6"},
		{"apac.anthropic.claude-3-7-sonnet-20250219-v1:0", "jp", "apac.anthropic.claude-3-7-sonnet-20250219-v1:0"},
		{"arn:aws:bedrock:us-east-1:123:inference-profile/us.anthropic.claude-opus-5-5", "us", "arn:aws:bedrock:us-east-1:123:inference-profile/us.anthropic.claude-opus-5-5"},
	}
	for _, c := range cases {
		if got := bedrockModelID(c.id, c.prefix); got != c.want {
			t.Errorf("bedrockModelID(%s, %s) = %s, want %s", c.id, c.prefix, got, c.want)
		}
	}
}

func TestBedrockPromptCachingSupport(t *testing.T) {
	yes := []string{
		"us.anthropic.claude-3-7-sonnet-20250219-v1:0",
		"anthropic.claude-3-5-haiku-20241022-v1:0",
		"global.anthropic.claude-opus-5-5",
		"eu.anthropic.claude-haiku-4-5-20251001-v1:0",
	}
	no := []string{
		"anthropic.claude-3-haiku-20240307-v1:0",
		"anthropic.claude-3-5-sonnet-20241022-v2:0",
		"amazon.nova-pro-v1:0",
	}
	for _, id := range yes {
		if !bedrockSupportsPromptCaching(id) {
			t.Errorf("%s should support prompt caching", id)
		}
	}
	for _, id := range no {
		if bedrockSupportsPromptCaching(id) {
			t.Errorf("%s should not support prompt caching", id)
		}
	}
}

func TestBedrockRegionResolution(t *testing.T) {
	orig := bedrockProfileRegion
	defer func() { bedrockProfileRegion = orig }()
	bedrockProfileRegion = func() string { return "eu-central-1" }

	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	if got := bedrockRegion(); got != "eu-central-1" {
		t.Fatalf("profile region = %s", got)
	}
	t.Setenv("AWS_DEFAULT_REGION", "ap-northeast-1")
	if got := bedrockRegion(); got != "ap-northeast-1" {
		t.Fatalf("AWS_DEFAULT_REGION = %s", got)
	}
	t.Setenv("AWS_REGION", "us-west-2")
	if got := bedrockRegion(); got != "us-west-2" {
		t.Fatalf("AWS_REGION = %s", got)
	}
	bedrockProfileRegion = func() string { return "" }
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	if got := bedrockRegion(); got != bedrockDefaultRegion {
		t.Fatalf("default = %s", got)
	}
}

func TestNewBedrockClientCachingAndPrefix(t *testing.T) {
	orig := bedrockProfileRegion
	defer func() { bedrockProfileRegion = orig }()
	bedrockProfileRegion = func() string { return "" }
	t.Setenv("AWS_REGION", "eu-west-1")
	t.Setenv(bedrockInferenceProfileEnv, "")

	opts := providerClientOptions{}
	opts.model.APIModel = "anthropic.claude-sonnet-4-6"
	c := newBedrockClient(opts).(*bedrockClient)
	child, ok := c.childProvider.(*anthropicClient)
	if !ok {
		t.Fatalf("child = %T", c.childProvider)
	}
	if child.providerOptions.model.APIModel != "eu.anthropic.claude-sonnet-4-6" {
		t.Fatalf("model = %s", child.providerOptions.model.APIModel)
	}
	if child.options.disableCache || !child.options.useBedrock {
		t.Fatalf("caching must stay on for Sonnet 4.6 on Bedrock: %+v", child.options)
	}

	opts.model.APIModel = "anthropic.claude-3-5-sonnet-20241022-v2:0"
	c = newBedrockClient(opts).(*bedrockClient)
	if !c.childProvider.(*anthropicClient).options.disableCache {
		t.Fatal("Claude 3.5 Sonnet has no prompt caching on Bedrock")
	}
}
