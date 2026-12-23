package retrieval

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
)

// msg is one stored message of a synthetic session.
type msg struct {
	id, role string
	parts    []map[string]any
}

func text(s string) map[string]any {
	return map[string]any{"type": "text", "data": map[string]any{"text": s}}
}
func call(name, input string) map[string]any {
	return map[string]any{"type": "tool_call", "data": map[string]any{"name": name, "input": input}}
}
func result(name, content string) map[string]any {
	return map[string]any{"type": "tool_result", "data": map[string]any{"name": name, "content": content}}
}

func (m msg) partsJSON() string {
	b, err := json.Marshal(m.parts)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// planted is a fact inserted after the filler of turn `turn`.
type planted struct {
	session string
	turn    int
	msgs    []msg
}

// query is one retrieval question and the message ids that answer it.
type query struct {
	class    string
	session  string
	text     string
	relevant []string
}

// Query classes. "beyond-cap" documents a known gap (the 32 KB per-message
// index cap) and is expected to score 0 with any lexical ranking.
const (
	classExact      = "exact"
	classKeyword    = "keyword"
	classParaphrase = "paraphrase"
	classEsToEn     = "es->en"
	classEnToEs     = "en->es"
	classToolOnly   = "tool-only"
	classDeepTool   = "deep-tool"
	classBeyondCap  = "beyond-cap"
	classLatest     = "latest-value"
)

var classOrder = []string{classExact, classKeyword, classParaphrase, classEsToEn, classEnToEs, classToolOnly, classDeepTool, classBeyondCap, classLatest}

const (
	sessEN     = "sess-en"    // English session: payment service work
	sessMixed  = "sess-mixed" // Spanish user, English assistant and tools
	turnsPer   = 90           // filler turns per session (4 messages each)
	corpusSeed = 20261223
)

var (
	nouns = []string{"payment", "invoice", "ledger", "webhook", "session", "cache", "database migration", "deploy script",
		"retry queue", "batch importer", "gateway", "auth middleware", "dashboard", "report generator", "config loader", "test fixtures"}
	files = []string{"internal/payments/charge.go", "internal/ledger/reconcile.go", "cmd/server/main.go", "web/src/dashboard.tsx",
		"internal/gateway/proxy.go", "scripts/deploy.sh", "internal/importer/batch.go", "internal/auth/middleware.go",
		"internal/reports/export.go", "config/config.yaml", "internal/cache/store.go", "internal/webhooks/dispatch.go"}
	enUser = []string{
		"please refactor the %s code in %s",
		"add unit tests for the %s in %s",
		"why does the %s fail on CI? look at %s",
		"run the %s benchmarks again and check %s",
		"update the docs for the %s, see %s",
		"clean up logging in the %s (%s)",
	}
	esUser = []string{
		"refactoriza el código de %s en %s",
		"añade tests unitarios para %s en %s",
		"¿por qué falla %s en CI? mira %s",
		"vuelve a ejecutar los benchmarks de %s y revisa %s",
		"actualiza la documentación de %s, ver %s",
		"limpia los logs de %s (%s)",
	}
	asstStart = []string{"Looking at %s now.", "Let me inspect %s first.", "Checking %s before changing anything."}
	asstEnd   = []string{
		"I updated the %s and the tests pass.",
		"The %s change is done; %d files touched.",
		"Done: the %s now handles errors and timeouts consistently (%d call sites).",
		"Refactor of the %s finished, %d lints fixed.",
	}
	tools = []string{"view", "bash", "grep", "edit"}
)

func goIdent(noun string) string {
	var sb strings.Builder
	for _, w := range strings.Fields(noun) {
		sb.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	return sb.String()
}

func fillerToolOutput(r *rand.Rand, tool, noun, file string) string {
	switch tool {
	case "bash":
		var lines []string
		for i := 0; i < 4+r.Intn(6); i++ {
			lines = append(lines, fmt.Sprintf("ok  \tgithub.com/acme/pay/internal/%s\t0.%03ds", strings.ReplaceAll(noun, " ", ""), r.Intn(1000)))
		}
		return strings.Join(lines, "\n")
	case "grep":
		return fmt.Sprintf("%s:%d:func handle%s(ctx context.Context) error {\n%s:%d:\treturn retry(ctx, %d)", file, 10+r.Intn(200), goIdent(noun), file, 20+r.Intn(200), r.Intn(9))
	case "edit":
		return fmt.Sprintf("edited %s: %d lines changed", file, 1+r.Intn(40))
	default:
		return fmt.Sprintf("package %s\n\n// %s handles the %s flow.\nfunc %s(ctx context.Context) error {\n\treturn nil\n}",
			strings.Split(file, "/")[1], goIdent(noun), noun, goIdent(noun))
	}
}

// fillerTurn returns the four messages of one ordinary turn.
func fillerTurn(r *rand.Rand, session string, turn int, spanish bool) []msg {
	noun := nouns[r.Intn(len(nouns))]
	file := files[r.Intn(len(files))]
	tool := tools[r.Intn(len(tools))]
	userTpl := enUser
	if spanish {
		userTpl = esUser
	}
	id := func(suffix string) string { return fmt.Sprintf("%s-t%03d-%s", session, turn, suffix) }
	return []msg{
		{id("u"), "user", []map[string]any{text(fmt.Sprintf(userTpl[r.Intn(len(userTpl))], noun, file))}},
		{id("a"), "assistant", []map[string]any{
			text(fmt.Sprintf(asstStart[r.Intn(len(asstStart))], file)),
			call(tool, fmt.Sprintf(`{"path":%q}`, file)),
		}},
		{id("t"), "tool", []map[string]any{result(tool, fillerToolOutput(r, tool, noun, file))}},
		{id("r"), "assistant", []map[string]any{text(fmt.Sprintf(asstEnd[r.Intn(len(asstEnd))], noun, 1+r.Intn(12)))}},
	}
}

// longLog returns n deterministic log lines with needle at line at.
func longLog(r *rand.Rand, n, at int, needle string) string {
	var lines []string
	for i := 0; i < n; i++ {
		if i == at {
			lines = append(lines, needle)
			continue
		}
		lines = append(lines, fmt.Sprintf("2026-12-01T10:%02d:%02dZ INFO worker-%d processed job %06d in %dms", i/60%60, i%60, r.Intn(8), r.Intn(999999), r.Intn(500)))
	}
	return strings.Join(lines, "\n")
}

func plantedFacts() []planted {
	r := rand.New(rand.NewSource(corpusSeed + 1))
	return []planted{
		// --- English session ---
		{sessEN, 3, []msg{{"F-forbidden", "user", []map[string]any{text("Important: never touch legacy/billing.go, it is frozen until the audit ends.")}}}},
		{sessEN, 8, []msg{{"F-retry", "assistant", []map[string]any{text("Decision: payment retries use exponential backoff with jitter, base delay 330 ms, capped at 5 attempts.")}}}},
		{sessEN, 12, []msg{{"F-oncall", "user", []map[string]any{text("FYI the on-call engineer this week is Marisol Vandeventer.")}}}},
		{sessEN, 15, []msg{{"F-batch1", "assistant", []map[string]any{text("I set the max batch size to 1000 in the importer for now.")}}}},
		{sessEN, 22, []msg{
			{"F-quota-call", "assistant", []map[string]any{call("bash", `{"command":"journalctl -u pando-data --since today"}`)}},
			{"F-quota", "tool", []map[string]any{result("bash", longLog(r, 160, 120, "2026-12-01T11:58:03Z FATAL storage: disk quota exceeded on /var/lib/pando-data (used 98.7%)"))}},
		}},
		{sessEN, 30, []msg{{"F-rollback", "user", []map[string]any{text("The rollback token is RBK-9Q4X-2231, keep it handy for tonight.")}}}},
		{sessEN, 38, []msg{{"F-batch2", "user", []map[string]any{text("Change the max batch size to 2500, the importer is too slow.")}}}},
		{sessEN, 45, []msg{{"F-flaky", "assistant", []map[string]any{text("Found it: TestLedgerReconcile is flaky because the clock is not mocked; it fails around midnight UTC.")}}}},
		{sessEN, 52, []msg{
			{"F-canary-call", "assistant", []map[string]any{call("bash", `{"command":"cat /var/log/importer/full.log"}`)}},
			{"F-canary", "tool", []map[string]any{result("bash", longLog(r, 700, 650, "WARN importer: canary marker CANARY-zx7714quartz observed"))}},
		}},
		{sessEN, 60, []msg{{"F-batch3", "assistant", []map[string]any{text("After the load test the max batch size is now 4093; that is the final value.")}}}},
		{sessEN, 70, []msg{{"F-hash", "tool", []map[string]any{result("bash", "build ok\nartifact sha256 9f3c1ab07e42d5c8\nuploaded to s3://acme-builds/pay/")}}}},

		// --- Mixed session ---
		{sessMixed, 4, []msg{{"G-port", "user", []map[string]any{text("La base de datos de staging escucha en el puerto 5544, no en el 5432.")}}}},
		{sessMixed, 10, []msg{{"G-deploy", "assistant", []map[string]any{text("We will deploy the release on Thursday at 18:00, right after the code freeze.")}}}},
		{sessMixed, 16, []msg{{"G-pnpm", "user", []map[string]any{text("Usa siempre pnpm, nunca npm, para instalar dependencias en el frontend.")}}}},
		{sessMixed, 20, []msg{{"G-timeout1", "user", []map[string]any{text("El timeout del gateway es de 30 segundos.")}}}},
		{sessMixed, 25, []msg{{"G-csv", "user", []map[string]any{text("El cliente pidió que los informes se exporten en formato CSV con separador punto y coma.")}}}},
		{sessMixed, 33, []msg{{"G-cache", "assistant", []map[string]any{text("Set cache.ttl_seconds to 900 in config/config.yaml; that fixes the stale dashboard numbers.")}}}},
		{sessMixed, 41, []msg{
			{"G-i18n-call", "assistant", []map[string]any{call("grep", `{"pattern":"rechazado"}`)}},
			{"G-i18n", "tool", []map[string]any{result("grep", `web/src/i18n/es.json:42:  "error_pago_rechazado": "El pago fue rechazado por el banco"`)}},
		}},
		{sessMixed, 55, []msg{{"G-timeout2", "user", []map[string]any{text("Sube el timeout del gateway a 45 segundos, 30 se queda corto.")}}}},
		{sessMixed, 63, []msg{{"G-owner", "assistant", []map[string]any{text("The ledger module is owned by the Atlas team; reviews go to Priya Raman.")}}}},
		{sessMixed, 72, []msg{{"G-wal", "tool", []map[string]any{result("bash", "PRAGMA journal_mode;\nwal\nPRAGMA busy_timeout;\n5000")}}}},
	}
}

func queries() []query {
	return []query{
		// exact identifiers
		{classExact, sessEN, "legacy/billing.go", []string{"F-forbidden"}},
		{classExact, sessEN, "RBK-9Q4X-2231", []string{"F-rollback"}},
		{classExact, sessEN, "Vandeventer", []string{"F-oncall"}},
		{classExact, sessEN, "TestLedgerReconcile", []string{"F-flaky"}},
		{classExact, sessMixed, "5544", []string{"G-port"}},
		{classExact, sessMixed, "cache.ttl_seconds", []string{"G-cache"}},
		{classExact, sessMixed, "pnpm", []string{"G-pnpm"}},
		// keyword overlap with the fact's wording
		{classKeyword, sessEN, "payment retries backoff", []string{"F-retry"}},
		{classKeyword, sessEN, "rollback token", []string{"F-rollback"}},
		{classKeyword, sessEN, "on-call engineer", []string{"F-oncall"}},
		{classKeyword, sessMixed, "deploy release Thursday", []string{"G-deploy"}},
		{classKeyword, sessMixed, "ledger module owner", []string{"G-owner"}},
		// paraphrase, same language
		{classParaphrase, sessEN, "which file are we forbidden to modify", []string{"F-forbidden"}},
		{classParaphrase, sessEN, "how long do we wait between failed charge attempts", []string{"F-retry"}},
		{classParaphrase, sessEN, "who is on duty for incidents", []string{"F-oncall"}},
		{classParaphrase, sessEN, "why is the reconciliation test unstable", []string{"F-flaky"}},
		{classParaphrase, sessMixed, "when is the rollout scheduled", []string{"G-deploy"}},
		{classParaphrase, sessMixed, "who reviews accounting code", []string{"G-owner"}},
		// Spanish query, English fact
		{classEsToEn, sessEN, "qué fichero no podemos tocar", []string{"F-forbidden"}},
		{classEsToEn, sessEN, "estrategia de reintentos de pagos", []string{"F-retry"}},
		{classEsToEn, sessEN, "quién está de guardia esta semana", []string{"F-oncall"}},
		{classEsToEn, sessMixed, "cuándo desplegamos la versión", []string{"G-deploy"}},
		{classEsToEn, sessMixed, "configuración de caché del panel", []string{"G-cache"}},
		// English query, Spanish fact
		{classEnToEs, sessMixed, "staging database port", []string{"G-port"}},
		{classEnToEs, sessMixed, "which package manager for the frontend", []string{"G-pnpm"}},
		{classEnToEs, sessMixed, "report export format", []string{"G-csv"}},
		{classEnToEs, sessMixed, "gateway timeout seconds", []string{"G-timeout2"}},
		// facts that exist only in tool output
		{classToolOnly, sessEN, "artifact sha256", []string{"F-hash"}},
		{classToolOnly, sessMixed, "pago rechazado", []string{"G-i18n"}},
		{classToolOnly, sessMixed, "journal_mode", []string{"G-wal"}},
		// deep inside a long tool output (past 2000 chars and line 100)
		{classDeepTool, sessEN, "disk quota exceeded", []string{"F-quota"}},
		// past the 32 KB per-message index cap: known gap
		{classBeyondCap, sessEN, "CANARY-zx7714quartz", []string{"F-canary"}},
		// value changed over time: the latest must rank first
		{classLatest, sessEN, "max batch size", []string{"F-batch3"}},
		{classLatest, sessMixed, "timeout del gateway", []string{"G-timeout2"}},
	}
}

// buildCorpus returns the sessions' messages in creation order.
func buildCorpus() map[string][]msg {
	r := rand.New(rand.NewSource(corpusSeed))
	byTurn := map[string]map[int][]msg{}
	for _, p := range plantedFacts() {
		if byTurn[p.session] == nil {
			byTurn[p.session] = map[int][]msg{}
		}
		byTurn[p.session][p.turn] = append(byTurn[p.session][p.turn], p.msgs...)
	}
	out := map[string][]msg{}
	for _, s := range []string{sessEN, sessMixed} {
		var ms []msg
		for t := 0; t < turnsPer; t++ {
			ms = append(ms, fillerTurn(r, s, t, s == sessMixed)...)
			ms = append(ms, byTurn[s][t]...)
		}
		out[s] = ms
	}
	return out
}
