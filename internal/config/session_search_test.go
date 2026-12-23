package config

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func TestSessionSearchResolveEmbedder(t *testing.T) {
	defaults := func(p string) string {
		return map[string]string{"ollama": "nomic-embed-text", "openai": "text-embedding-3-small"}[p]
	}
	rem := RemembrancesConfig{DocumentEmbeddingProvider: "Ollama", DocumentEmbeddingBaseURL: "http://gpu:11434", DocumentEmbeddingAPIKey: "k"}
	cases := []struct {
		name       string
		ss         SessionSearchConfig
		wantID     string
		wantURL    string
		wantShared bool
	}{
		{"empty reuses remembrances", SessionSearchConfig{}, "ollama/nomic-embed-text", "http://gpu:11434", true},
		{"same model is shared", SessionSearchConfig{EmbeddingModel: " nomic-embed-text "}, "ollama/nomic-embed-text", "http://gpu:11434", true},
		{"multilingual model inherits provider and URL", SessionSearchConfig{EmbeddingModel: "bge-m3"}, "ollama/bge-m3", "http://gpu:11434", false},
		{"other provider does not inherit URL", SessionSearchConfig{EmbeddingProvider: "OpenAI"}, "openai/text-embedding-3-small", "", false},
		{"own URL only", SessionSearchConfig{EmbeddingBaseURL: "http://cpu:11434"}, "ollama/nomic-embed-text", "http://cpu:11434", false},
	}
	for _, c := range cases {
		got, shared := c.ss.ResolveEmbedder(rem, defaults)
		if got.ID() != c.wantID || got.BaseURL != c.wantURL || shared != c.wantShared {
			t.Errorf("%s: got %+v id=%q shared=%v", c.name, got, got.ID(), shared)
		}
	}
	if got, _ := (SessionSearchConfig{EmbeddingProvider: "openai"}).ResolveEmbedder(rem, defaults); got.APIKey != "" {
		t.Error("api key leaked to another provider")
	}
}

func TestSessionSearchConfigJSON(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"sessionSearch":{"embeddingModel":"bge-m3","semantic":false}}`), &c); err != nil {
		t.Fatal(err)
	}
	if c.SessionSearch.EmbeddingModel != "bge-m3" || c.SessionSearch.SemanticEnabled() {
		t.Fatalf("decoded %+v", c.SessionSearch)
	}
	if !(SessionSearchConfig{}).SemanticEnabled() {
		t.Fatal("semantic must default to on")
	}
}

// TestSessionSearchConfigViper: the config file keys reach the struct through
// viper (the path a real load takes), in JSON and TOML spelling.
func TestSessionSearchConfigViper(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	for _, c := range []struct{ typ, body string }{
		{"json", `{"sessionSearch":{"embeddingModel":"bge-m3","embeddingBaseURL":"http://cpu:11434"}}`},
		{"toml", "[SessionSearch]\nEmbeddingModel = \"bge-m3\"\nEmbeddingBaseURL = \"http://cpu:11434\"\n"},
	} {
		v := viper.New()
		v.SetConfigType(c.typ)
		if err := v.ReadConfig(strings.NewReader(c.body)); err != nil {
			t.Fatal(err)
		}
		var loaded Config
		if err := v.Unmarshal(&loaded); err != nil {
			t.Fatal(err)
		}
		if loaded.SessionSearch.EmbeddingModel != "bge-m3" || loaded.SessionSearch.EmbeddingBaseURL != "http://cpu:11434" {
			t.Fatalf("%s: %+v", c.typ, loaded.SessionSearch)
		}
	}
}
