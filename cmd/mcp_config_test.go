package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestWriteMCPClientConfig(t *testing.T) {
	var b bytes.Buffer
	if err := writeMCPClientConfig(&b, "claude", mcpConfigOptions{profile: "readonly", compact: true}); err != nil {
		t.Fatal(err)
	}
	var claude struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b.Bytes(), &claude); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(claude.MCPServers["pando"].Args, " ")
	if claude.MCPServers["pando"].Command != "pando" || got != "mcp-server --no-http --profile readonly --compact" {
		t.Fatalf("claude stdio: %s", b.String())
	}

	b.Reset()
	if err := writeMCPClientConfig(&b, "generic", mcpConfigOptions{url: "https://localhost:8765/", compact: true}); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{`"url": "https://localhost:8765/api/v1/mcp"`, `"Authorization": "Bearer ${PANDO_TOKEN}"`, `"X-Pando-Tools": "compact"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("generic http missing %s:\n%s", want, s)
		}
	}

	b.Reset()
	if err := writeMCPClientConfig(&b, "opencode", mcpConfigOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"type": "local"`) || !strings.Contains(b.String(), `"mcp-server"`) {
		t.Fatalf("opencode: %s", b.String())
	}

	b.Reset()
	if err := writeMCPClientConfig(&b, "codex", mcpConfigOptions{url: "https://h:1"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `bearer_token_env_var = "PANDO_TOKEN"`) || !strings.Contains(b.String(), "[mcp_servers.pando]") {
		t.Fatalf("codex: %s", b.String())
	}

	if err := writeMCPClientConfig(&b, "vim", mcpConfigOptions{}); err == nil {
		t.Fatal("accepted an unknown client")
	}
	if err := writeMCPClientConfig(&b, "claude", mcpConfigOptions{url: "https://h:1", profile: "readonly"}); err == nil {
		t.Fatal("accepted stdio-only flags with --url")
	}
}
