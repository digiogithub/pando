package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/digiogithub/pando/internal/skills"
)

func TestSkillProposalEndpoints(t *testing.T) {
	work, home := t.TempDir(), t.TempDir()
	prev := proposalManagerFor
	proposalManagerFor = func() *skills.ProposalManager { return skills.NewProposalManager(work, home) }
	t.Cleanup(func() { proposalManagerFor = prev })

	p, err := proposalManagerFor().ProposeNewSkill(skills.NewSkillRequest{Name: "demo-skill", Description: "Demo.", Body: "1. Do it."})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	s := &Server{}
	mux.HandleFunc("GET /api/v1/skills/proposals", s.handleListSkillProposals)
	mux.HandleFunc("GET /api/v1/skills/proposals/count", s.handleSkillProposalCount)
	mux.HandleFunc("POST /api/v1/skills/proposals/seen", s.handleSkillProposalsSeen)
	mux.HandleFunc("GET /api/v1/skills/proposals/{id}", s.handleGetSkillProposal)
	mux.HandleFunc("POST /api/v1/skills/proposals/{id}/apply", s.handleApplySkillProposal)
	mux.HandleFunc("POST /api/v1/skills/proposals/{id}/reject", s.handleRejectSkillProposal)
	do := func(method, path string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	if code, body := do("GET", "/api/v1/skills/proposals?status=pending"); code != 200 || body["pending"].(float64) != 1 {
		t.Fatalf("list: %d %v", code, body)
	}
	if code, _ := do("GET", "/api/v1/skills/proposals?status=bogus"); code != 400 {
		t.Fatalf("bad status: %d", code)
	}
	if code, body := do("GET", "/api/v1/skills/proposals/count"); code != 200 || body["new"].(float64) != 1 {
		t.Fatalf("count: %d %v", code, body)
	}
	if code, _ := do("POST", "/api/v1/skills/proposals/seen"); code != 200 {
		t.Fatalf("seen: %d", code)
	}
	if _, body := do("GET", "/api/v1/skills/proposals/count"); body["new"].(float64) != 0 {
		t.Fatalf("count after seen: %v", body)
	}
	if code, body := do("GET", "/api/v1/skills/proposals/"+p.ID); code != 200 || body["kind"] != "new_skill" || body["diff"] == "" {
		t.Fatalf("get: %d %v", code, body)
	}
	if code, body := do("POST", "/api/v1/skills/proposals/"+p.ID+"/apply"); code != 200 || body["ledger_id"] == "" {
		t.Fatalf("apply: %d %v", code, body)
	}
	if _, err := os.Stat(filepath.Join(work, ".pando", "skills", "demo-skill", "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	if code, _ := do("POST", "/api/v1/skills/proposals/"+p.ID+"/apply"); code != 409 {
		t.Fatalf("re-apply: %d", code)
	}
	if code, _ := do("POST", "/api/v1/skills/proposals/nope/reject"); code != 404 {
		t.Fatalf("reject missing: %d", code)
	}
}
