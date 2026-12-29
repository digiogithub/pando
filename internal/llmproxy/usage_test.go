package llmproxy

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
)

func TestUsageMeterReadsSplitSSEAndJSON(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	r.Header.Set("X-Claude-Code-Request-Class", "auxiliary")
	_, m := startUsage(r, "messages", models.Model{ID: "m"}, true)
	m.setPassthrough(200, "text/event-stream")
	stream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":12,\"cache_read_input_tokens\":3000,\"output_tokens\":1}}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":40}}\n\n"
	for i := 0; i < len(stream); i += 7 { // split mid-line
		end := min(i+7, len(stream))
		m.observe([]byte(stream[i:end]))
	}
	if m.rec.InputTokens != 12 || m.rec.CacheReadTokens != 3000 || m.rec.OutputTokens != 40 || m.rec.RequestClass != "auxiliary" {
		t.Fatalf("sse usage: %+v", m.rec)
	}

	_, j := startUsage(r, "messages", models.Model{ID: "m"}, false)
	j.setPassthrough(200, "application/json")
	j.observe([]byte(`{"id":"x","usage":{"input_tokens":5,`))
	j.observe([]byte(`"output_tokens":7}}`))
	j.mu.Lock()
	if j.sniff.Len() == 0 {
		t.Fatal("json body not collected")
	}
	j.mu.Unlock()
}

func TestUsageCost(t *testing.T) {
	m := models.Model{CostPer1MIn: 3, CostPer1MOut: 15, CostPer1MInCached: 0.3}
	got := usageCost(m, UsageRecord{InputTokens: 1_000_000, OutputTokens: 100_000, CacheReadTokens: 1_000_000})
	if want := 3 + 1.5 + 0.3; got < want-1e-9 || got > want+1e-9 {
		t.Fatalf("cost %v want %v", got, want)
	}
}

func TestPassthroughUsageLandsInLedger(t *testing.T) {
	up := newFakeAnthropic(t)
	loadAnthropicAccountConfig(t, up.srv.URL)
	if err := os.MkdirAll(config.GlobalConfigDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	s := NewServer(ProxyConfig{APIKey: "proxy-token"})
	reqBody := `{"model":"anthropic.claude-sonnet-4-6","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`
	rec := messagesRequest(t, s, "/v1/messages", reqBody, map[string]string{"Authorization": "Bearer proxy-token"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	// count_tokens is not a model call and must not be metered.
	messagesRequest(t, s, "/v1/messages/count_tokens", `{"model":"anthropic.claude-sonnet-4-6","messages":[]}`, map[string]string{"Authorization": "Bearer proxy-token"})

	sum, err := SummarizeUsage(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(sum) != 1 {
		t.Fatalf("summary: %+v", sum)
	}
	got := sum[0]
	if got.Requests != 1 || got.Passthrough != 1 || got.InputTokens != 10 || got.CacheReadTokens != 9000 || !strings.Contains(got.Model, "claude") {
		t.Fatalf("summary row: %+v", got)
	}
}
