package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/digiogithub/pando/internal/config"
)

func callNativeServerTools(t *testing.T, method, body string) (*httptest.ResponseRecorder, NativeServerToolsResponse) {
	t.Helper()
	s := &Server{}
	req := httptest.NewRequest(method, "/api/v1/config/native-server-tools", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	s.handleConfigNativeServerTools(rec, req)
	var resp NativeServerToolsResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v (%s)", err, rec.Body.String())
		}
	}
	return rec, resp
}

func TestNativeServerToolsSettingsRoundTrip(t *testing.T) {
	resetProviderAccountsTestConfig(t)

	// Default: everything off, lists never null.
	rec, got := callNativeServerTools(t, http.MethodGet, "")
	if rec.Code != http.StatusOK || got.WebSearch || got.WebFetch || got.MaxUses != 0 {
		t.Fatalf("default = %d %+v", rec.Code, got)
	}
	if !strings.Contains(rec.Body.String(), `"allowedDomains":[]`) || !strings.Contains(rec.Body.String(), `"agentOverrides":[]`) {
		t.Fatalf("lists must be [] not null: %s", rec.Body.String())
	}

	body := `{"webSearch":true,"webFetch":true,"maxUses":5,"allowedDomains":[" HTTPS://Docs.Example.com/ ","docs.example.com",""],"blockedDomains":[]}`
	rec, got = callNativeServerTools(t, http.MethodPut, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("put status = %d body = %s", rec.Code, rec.Body.String())
	}
	if !got.WebSearch || !got.WebFetch || got.MaxUses != 5 || len(got.AllowedDomains) != 1 || got.AllowedDomains[0] != "docs.example.com" {
		t.Fatalf("put response = %+v", got)
	}
	// Live config and the effective per-agent settings follow.
	if n := config.NativeServerToolsForAgent(config.AgentCoder); !n.WebSearch || n.MaxUses != 5 {
		t.Fatalf("effective coder settings = %+v", n)
	}
	// Persisted to the config file.
	data, err := os.ReadFile(filepath.Join(config.Get().WorkingDir, ".pando.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "nativeServerTools") || !strings.Contains(string(data), "docs.example.com") {
		t.Fatalf("config file lacks the block: %s", data)
	}
	rec, got = callNativeServerTools(t, http.MethodGet, "")
	if rec.Code != http.StatusOK || !got.WebSearch || got.MaxUses != 5 {
		t.Fatalf("get after put = %+v", got)
	}

	// Both domain lists: rejected, config untouched.
	rec, _ = callNativeServerTools(t, http.MethodPut, `{"webSearch":true,"allowedDomains":["a.com"],"blockedDomains":["b.com"]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("both lists status = %d", rec.Code)
	}
	if n := config.GlobalNativeServerTools(); len(n.BlockedDomains) != 0 || n.MaxUses != 5 {
		t.Fatalf("rejected update changed config: %+v", n)
	}

	// Switching everything off removes the block.
	rec, got = callNativeServerTools(t, http.MethodPut, `{"webSearch":false,"webFetch":false,"maxUses":0,"allowedDomains":[],"blockedDomains":[]}`)
	if rec.Code != http.StatusOK || got.WebSearch || got.WebFetch {
		t.Fatalf("off = %d %+v", rec.Code, got)
	}
	if config.Get().NativeServerTools != nil {
		t.Fatal("all-default settings must clear the block")
	}
}
