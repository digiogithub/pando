package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/pkg/extension"
)

type apiModeExt struct{}

func (apiModeExt) ExtensionInfo() extension.Info { return extension.Info{ID: "modes.api"} }
func (apiModeExt) Modes(context.Context) ([]extension.Mode, string) {
	return []extension.Mode{
		{ID: "code", Label: "Code", Description: "Work on code"},
		{ID: "write", Label: "Write", Description: "Draft text"},
	}, "code"
}

func modesCall(t *testing.T, s *Server, h http.HandlerFunc, method, target, body string) ModesResponse {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	h(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s %s = %d %s", method, target, rec.Code, rec.Body.String())
	}
	var out ModesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestModesEndpoints(t *testing.T) {
	resetProviderAccountsTestConfig(t)
	s := &Server{}

	// No provider: a plain Pando reports nothing and keeps its model picker.
	extensions.SetModeProvidersForTests(nil)
	if got := modesCall(t, s, s.handleGetModes, "GET", "/api/v1/modes", ""); got.Available || len(got.Modes) != 0 {
		t.Fatalf("plain Pando = %+v", got)
	}

	extensions.SetModeProvidersForTests([]extension.ModeProvider{apiModeExt{}})
	extensions.ResetSessionModesForTests()
	t.Cleanup(func() { extensions.SetModeProvidersForTests(nil); extensions.ResetSessionModesForTests() })

	got := modesCall(t, s, s.handleGetModes, "GET", "/api/v1/modes?sessionId=s1", "")
	if !got.Available || len(got.Modes) != 2 || got.Selected != "code" || got.Default != "code" {
		t.Fatalf("list = %+v", got)
	}

	got = modesCall(t, s, s.handleSetSessionMode, "PUT", "/api/v1/modes/active", `{"sessionId":"s1","mode":"write"}`)
	if got.Selected != "write" {
		t.Fatalf("session mode = %+v", got)
	}
	if other := modesCall(t, s, s.handleGetModes, "GET", "/api/v1/modes?sessionId=s2", ""); other.Selected != "code" {
		t.Fatalf("other session leaked: %+v", other)
	}

	rec := httptest.NewRecorder()
	s.handleSetSessionMode(rec, httptest.NewRequest("PUT", "/api/v1/modes/active", bytes.NewBufferString(`{"sessionId":"s1","mode":"nope"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown mode status = %d", rec.Code)
	}

	// The user default applies to sessions with no choice of their own.
	_ = config.Get()
	got = modesCall(t, s, s.handleSetDefaultMode, "PUT", "/api/v1/modes/default", `{"mode":"write"}`)
	if got.UserDefault != "write" || got.Selected != "write" {
		t.Fatalf("default = %+v", got)
	}
}

// CORE-19: a hidden coder model refuses every model switch, Auto included.
func TestSetActiveModelRefusedWhenModelHidden(t *testing.T) {
	resetProviderAccountsTestConfig(t)
	extensions.SetUIPolicyResolver(func(context.Context) extensions.UIPolicy {
		return extensions.UIPolicy{HiddenSections: []string{"agents.coder.model"}}
	})
	t.Cleanup(func() { extensions.SetUIPolicyResolver(nil) })

	s := &Server{}
	for _, model := range []string{"copilot.gpt-5.4", "auto"} {
		rec := httptest.NewRecorder()
		s.handleSetActiveModel(rec, httptest.NewRequest("PUT", "/api/v1/models/active",
			bytes.NewBufferString(`{"model":"`+model+`","sessionId":"s1"}`)))
		if rec.Code != http.StatusConflict || !bytes.Contains(rec.Body.Bytes(), []byte("config_key_locked")) {
			t.Fatalf("%s: status = %d body = %s", model, rec.Code, rec.Body.String())
		}
	}
}
