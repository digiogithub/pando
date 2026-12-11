package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/digiogithub/pando/internal/sessioncron"
)

type cronTestServer struct {
	*Server
	mux *http.ServeMux
}

func newCronTestServer(t *testing.T) (*cronTestServer, *sessioncron.Service) {
	t.Helper()
	svc := sessioncron.New(sessioncron.Options{
		IsBusy: func(string) bool { return false },
		Fire:   func(context.Context, sessioncron.Job) error { return nil },
	})
	prev := sessioncron.Default()
	sessioncron.SetDefault(svc)
	t.Cleanup(func() { sessioncron.SetDefault(prev) })
	mux := http.NewServeMux()
	s := &Server{}
	mux.HandleFunc("GET /api/v1/sessions/{id}/crons", s.handleListSessionCrons)
	mux.HandleFunc("DELETE /api/v1/sessions/{id}/crons/{cronId}", s.handleDeleteSessionCron)
	return &cronTestServer{Server: s, mux: mux}, svc
}

func serveCron(s *cronTestServer, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

func TestSessionCronsListAndDelete(t *testing.T) {
	s, svc := newCronTestServer(t)
	a, _ := svc.Create(sessioncron.CreateParams{SessionID: "s1", Cron: "*/5 * * * *", Prompt: "check", Recurring: true})
	_, _ = svc.Create(sessioncron.CreateParams{SessionID: "s2", Cron: "*/5 * * * *", Prompt: "other", Recurring: true})

	rec := serveCron(s, http.MethodGet, "/api/v1/sessions/s1/crons")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var out struct {
		Crons []cronJobResponse `json:"crons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Crons) != 1 || out.Crons[0].ID != a.ID || out.Crons[0].Schedule != "every 5 minutes" || out.Crons[0].NextFire == "" {
		t.Fatalf("unexpected list: %+v", out.Crons)
	}

	// Another session cannot delete it.
	if rec := serveCron(s, http.MethodDelete, "/api/v1/sessions/s2/crons/"+a.ID); rec.Code != http.StatusNotFound {
		t.Fatalf("cross-session delete status %d", rec.Code)
	}
	if rec := serveCron(s, http.MethodDelete, "/api/v1/sessions/s1/crons/"+a.ID); rec.Code != http.StatusOK {
		t.Fatalf("delete status %d", rec.Code)
	}
	if svc.Count("s1") != 0 {
		t.Fatal("job not deleted")
	}
}

func TestSessionCronsListEmptyWhenDisabled(t *testing.T) {
	s, _ := newCronTestServer(t)
	sessioncron.SetDefault(nil)
	rec := serveCron(s, http.MethodGet, "/api/v1/sessions/s1/crons")
	if rec.Code != http.StatusOK || rec.Body.String() == "" {
		t.Fatalf("status %d", rec.Code)
	}
	var out struct {
		Crons []cronJobResponse `json:"crons"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Crons == nil || len(out.Crons) != 0 {
		t.Fatalf("want empty array, got %+v", out.Crons)
	}
}
