package cmd

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/extensions"
	"github.com/digiogithub/pando/internal/hostgate"
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llmproxy"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var launchCmd = &cobra.Command{
	Use:   "launch",
	Short: "Launch a coding agent wired to Pando's providers",
	Long: `Launch an external coding agent with its model traffic routed through an
embedded Pando LLM proxy, so it can use any provider configured in Pando.`,
}

var launchClaudeCmd = &cobra.Command{
	Use:   "claude [flags] [-- claude-args...]",
	Short: "Launch Claude Code through Pando's LLM proxy",
	Long: `Start an embedded Pando LLM proxy on a free local port with a one-off
token, then run Claude Code with ANTHROPIC_BASE_URL, ANTHROPIC_AUTH_TOKEN and
the model tier variables pointing at it. The proxy stops when Claude Code exits.

Anthropic API keys, GitHub Copilot Claude models (that advertise /v1/messages)
and Ollama receive Claude Code's requests unchanged (prompt caching, thinking
and token counting keep working); other providers are translated.

Without --model, an interactive picker preselects the model of Pando's coder
agent. Arguments after "--" go to Claude Code unchanged.`,
	Example: `
  # Pick a model interactively
  pando launch claude

  # Non-interactive, with a small model for background work
  pando launch claude --model copilot.claude-sonnet-4.5 --small-model copilot.claude-haiku-4.5 --yes

  # Pass arguments to Claude Code
  pando launch claude --model anthropic.claude-sonnet-4-6 -- -p "explain this repo"

  # Use a "pando llm-proxy" already running on port 11435
  pando launch claude --reuse --model copilot.gpt-5.2

  # Print the environment for a separately started "pando llm-proxy"
  pando launch claude --model ollama.qwen3-coder --print-env`,
	RunE: runLaunch(claudeAgent),
}

var launchCodexCmd = &cobra.Command{
	Use:   "codex [flags] [-- codex-args...]",
	Short: "Launch OpenAI Codex CLI through Pando's LLM proxy",
	Long: `Start an embedded Pando LLM proxy on a free local port with a one-off
token, then run Codex with a "pando" model provider (Responses API on the
proxy's /v1) selected through -c overrides, the token in PANDO_PROXY_TOKEN and
the chosen model. Your ~/.codex config is not touched. The proxy stops when
Codex exits.

Codex only speaks the Responses API, which the proxy translates to any Pando
provider; reasoning items and hosted tools (web search) are not forwarded.
Arguments after "--" go to Codex unchanged (for example "exec" and a prompt).`,
	Example: `
  # Pick a model interactively
  pando launch codex

  # Non-interactive run
  pando launch codex --model copilot.gpt-5.2 --yes -- exec "explain this repo"`,
	RunE: runLaunch(codexAgent),
}

var launchOpenCodeCmd = &cobra.Command{
	Use:   "opencode [flags] [-- opencode-args...]",
	Short: "Launch opencode through Pando's LLM proxy",
	Long: `Start an embedded Pando LLM proxy on a free local port with a one-off
token, then run opencode with a "pando" provider (OpenAI-compatible, pointing
at the proxy's /v1) injected through OPENCODE_CONFIG_CONTENT, and the chosen
models as "model" and "small_model". Your opencode config files are not
touched; the injected config is merged over them. The proxy stops when
opencode exits.

Without --model, an interactive picker preselects the model of Pando's coder
agent. Arguments after "--" go to opencode unchanged.`,
	Example: `
  # Pick a model interactively
  pando launch opencode

  # Non-interactive run
  pando launch opencode --model copilot.gpt-5.2 --yes -- run "explain this repo"

  # Use a "pando llm-proxy" already running on port 11435
  pando launch opencode --reuse --api-key secret --model ollama.qwen3-coder`,
	RunE: runLaunch(openCodeAgent),
}

func init() {
	rootCmd.AddCommand(launchCmd)
	launchCmd.AddCommand(launchClaudeCmd, launchCodexCmd, launchOpenCodeCmd)
	f := launchClaudeCmd.Flags()
	addLaunchFlags(f)
	f.String("opus-model", "", "Model for the Opus tier (default: --model)")
	f.String("subagent-model", "", "Model for Claude Code subagents (default: Claude Code's choice)")
	f.Bool("no-passthrough", false, "Translate every request instead of forwarding to native Messages APIs")
	addLaunchFlags(launchOpenCodeCmd.Flags())
	addLaunchFlags(launchCodexCmd.Flags())
}

// addLaunchFlags declares the flags every launch target shares.
func addLaunchFlags(f *pflag.FlagSet) {
	f.String("model", "", "Main model (session default; Claude Code's Sonnet tier)")
	f.String("small-model", "", "Small model for background work (titles, summaries; Claude Code's Haiku tier). Default: a small model of the main model's family on the same provider")
	f.Bool("yes", false, "Never prompt; use --model or Pando's coder model")
	f.Int("port", 0, "Proxy port (0 picks a free port)")
	f.Bool("print-env", false, "Print the environment as shell exports for a running `pando llm-proxy` and exit")
	f.String("api-key", "", "With --print-env or --reuse: the --api-key of the running proxy")
	f.Bool("reuse", false, "Use a `pando llm-proxy` already running on --port (default 11435) instead of starting one; also automatic when --port names a running Pando proxy")
	f.Bool("debug", false, "Enable debug logging")
}

// launchAgent describes a coding agent `pando launch` can start.
type launchAgent struct {
	name        string // subcommand and binary name
	display     string // human name
	installHint string
	// env returns the variables that point the agent at the proxy. baseURL
	// is the proxy root (no /v1).
	env func(baseURL, token string, picked claudeLaunchModels, passthrough bool) map[string]string
	// args returns arguments placed before the user's (nil for none).
	args func(baseURL string, picked claudeLaunchModels) []string
	// warnings reports local settings that would override the injected ones.
	warnings func(cwd string) []string
}

var claudeAgent = launchAgent{
	name:        "claude",
	display:     "Claude Code",
	installHint: "install Claude Code first (https://code.claude.com)",
	env:         claudeLaunchEnv,
	warnings:    claudeSettingsConflicts,
}

var codexAgent = launchAgent{
	name:        "codex",
	display:     "Codex",
	installHint: "install Codex CLI first (https://developers.openai.com/codex)",
	env:         codexLaunchEnv,
	args:        codexLaunchArgs,
}

var openCodeAgent = launchAgent{
	name:        "opencode",
	display:     "opencode",
	installHint: "install opencode first (https://opencode.ai)",
	env:         openCodeLaunchEnv,
}

type claudeLaunchModels struct {
	main, opus, small, subagent models.Model
	mainAccount                 config.ProviderAccount
}

// runLaunch returns the RunE of a launch subcommand for agent.
func runLaunch(agent launchAgent) func(cmd *cobra.Command, args []string) error {
	return func(cmd *cobra.Command, args []string) error { return launchWith(agent, cmd, args) }
}

func launchWith(agent launchAgent, cmd *cobra.Command, args []string) error {
	flags := cmd.Flags()
	debug, _ := flags.GetBool("debug")
	yes, _ := flags.GetBool("yes")
	printEnv, _ := flags.GetBool("print-env")
	port, _ := flags.GetInt("port")
	noPassthrough := false
	if flags.Lookup("no-passthrough") != nil {
		noPassthrough, _ = flags.GetBool("no-passthrough")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	cfg, err := config.Load(cwd, debug, "")
	if err != nil {
		return err
	}
	if err := checkProjectTrust(false); err != nil {
		return err
	}

	agentBin := ""
	if !printEnv {
		if agentBin, err = exec.LookPath(agent.name); err != nil {
			return fmt.Errorf("%s not found in PATH; %s", agent.name, agent.installHint)
		}
	}

	// --print-env only prints settings for a proxy that runs elsewhere.
	stopExtensions := func() {}
	if !printEnv {
		stopExtensions = extensions.LoadStandalone(context.Background())
		defer func() { stopExtensions() }()
		cfg = config.Get()
		// The proxy would refuse its model calls, but the agent has tools of its
		// own and may have its own credentials.
		if err := hostgate.Check(context.Background()); err != nil {
			return err
		}
	}

	warmCtx, cancelWarm := context.WithTimeout(context.Background(), 15*time.Second)
	llmproxy.WarmModels(warmCtx)
	cancelWarm()

	picked, err := pickClaudeModels(cmd, cfg, yes)
	if err != nil {
		return err
	}

	tiers := map[string]string{
		"opus":   string(picked.opus.ID),
		"sonnet": string(picked.main.ID),
		"haiku":  string(picked.small.ID),
	}

	if printEnv {
		apiKey, _ := flags.GetString("api-key")
		if port == 0 {
			port = defaultLLMProxyPort
		}
		if apiKey == "" {
			apiKey = "pando"
		}
		env := agent.env(fmt.Sprintf("http://localhost:%d", port), apiKey, picked, !noPassthrough)
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("export %s=%s\n", k, strconv.Quote(env[k]))
		}
		if agent.args != nil {
			quoted := []string{agent.name}
			for _, a := range agent.args(fmt.Sprintf("http://localhost:%d", port), picked) {
				quoted = append(quoted, shellQuote(a))
			}
			fmt.Printf("# then run: %s\n", strings.Join(quoted, " "))
		}
		return nil
	}

	reuse, _ := flags.GetBool("reuse")
	if !reuse && flags.Changed("port") && port > 0 && runningPandoProxy(port) {
		reuse = true
	}
	var (
		token, baseURL string
		server         *llmproxy.LLMProxyServer
	)
	if reuse {
		if port == 0 {
			port = defaultLLMProxyPort
		}
		if !runningPandoProxy(port) {
			return fmt.Errorf("--reuse: no Pando LLM proxy answers on port %d (start one with `pando llm-proxy --port %d`)", port, port)
		}
		token, _ = flags.GetString("api-key")
		if token == "" {
			token = "pando"
		}
		baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
		fmt.Fprintf(os.Stderr, "pando: reusing the LLM proxy on %s (its tier aliases and passthrough settings apply)\n", baseURL)
	} else if server, baseURL, token, err = startEmbeddedProxy(port, debug, noPassthrough, tiers); err != nil {
		return err
	}
	if server != nil {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = server.Shutdown(ctx)
		}()
	}

	if agent.warnings != nil {
		for _, w := range agent.warnings(cwd) {
			fmt.Fprintln(os.Stderr, "pando: warning:", w)
		}
	}
	fmt.Fprintf(os.Stderr, "pando: %s -> %s via %s (proxy %s)\n", agent.display, picked.main.ID, picked.mainAccount.Type, baseURL)

	env := agent.env(baseURL, token, picked, !noPassthrough)
	if agent.args != nil {
		args = append(agent.args(baseURL, picked), args...)
	}
	child := exec.Command(agentBin, args...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.Env = mergeEnv(os.Environ(), env)

	// The terminal delivers Ctrl+C to Claude Code too; Pando must outlive it to
	// keep serving the proxy, and forwards termination requests.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	if err := child.Start(); err != nil {
		return fmt.Errorf("start %s: %w", agent.name, err)
	}
	go func() {
		for sig := range sigs {
			if sig != os.Interrupt && child.Process != nil {
				_ = child.Process.Signal(sig)
			}
		}
	}()
	waitErr := child.Wait()

	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		if server != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = server.Shutdown(ctx)
			cancel()
		}
		stopExtensions() // os.Exit skips the deferred call
		os.Exit(exitErr.ExitCode())
	}
	return waitErr
}

// startEmbeddedProxy starts a one-off proxy on 127.0.0.1:port (0 = free
// port) guarded by a random token.
func startEmbeddedProxy(port int, debug, noPassthrough bool, tiers map[string]string) (*llmproxy.LLMProxyServer, string, string, error) {
	token, err := randomToken()
	if err != nil {
		return nil, "", "", err
	}
	server := llmproxy.NewServer(llmproxy.ProxyConfig{
		Host:          "127.0.0.1",
		Port:          port,
		APIKey:        token,
		Debug:         debug,
		NoPassthrough: noPassthrough,
		TierModels:    tiers,
	})
	ln, err := server.Listen()
	if err != nil {
		return nil, "", "", fmt.Errorf("start proxy: %w", err)
	}
	go func() { _ = server.Serve(ln) }()
	return server, "http://" + ln.Addr().(*net.TCPAddr).AddrPort().String(), token, nil
}

// runningPandoProxy reports whether a Pando LLM proxy answers GET /health on
// 127.0.0.1:port.
func runningPandoProxy(port int) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var body struct {
		Status    string `json:"status"`
		Providers *int   `json:"providers"`
	}
	return resp.StatusCode == http.StatusOK &&
		json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&body) == nil &&
		body.Status == "ok" && body.Providers != nil
}

// pickClaudeModels resolves the tier models from flags, Pando's agent
// configuration and, when interactive, a picker.
func pickClaudeModels(cmd *cobra.Command, cfg *config.Config, yes bool) (claudeLaunchModels, error) {
	flags := cmd.Flags()
	mainID, _ := flags.GetString("model")
	opusID, _ := flags.GetString("opus-model")
	smallID, _ := flags.GetString("small-model")
	subID, _ := flags.GetString("subagent-model")

	agentModel := func(names ...config.AgentName) string {
		for _, n := range names {
			if a, ok := cfg.Agents[n]; ok && a.Model != "" {
				return string(a.Model)
			}
		}
		return ""
	}

	if mainID == "" {
		def := agentModel(config.AgentCoder)
		interactive := !yes && isatty.IsTerminal(os.Stdin.Fd())
		if interactive {
			chosen, err := promptModel(llmproxy.AvailableModels(), def)
			if err != nil {
				return claudeLaunchModels{}, err
			}
			mainID = chosen
		} else {
			mainID = def
		}
	}
	if mainID == "" {
		return claudeLaunchModels{}, errors.New("no model: pass --model or configure Pando's coder agent")
	}

	var out claudeLaunchModels
	m, acc, ok := llmproxy.ResolveModel(mainID)
	if !ok {
		return out, fmt.Errorf("model %q not found or no provider configured for it (see `pando llm-proxy` GET /v1/models)", mainID)
	}
	out.main, out.mainAccount = m, acc

	resolveOr := func(id string, fallback models.Model) (models.Model, error) {
		if id == "" {
			return fallback, nil
		}
		m, _, ok := llmproxy.ResolveModel(id)
		if !ok {
			return models.Model{}, fmt.Errorf("model %q not found or no provider configured for it", id)
		}
		return m, nil
	}
	var err error
	if out.opus, err = resolveOr(opusID, out.main); err != nil {
		return out, err
	}
	if smallID == "" {
		// Background work (titles, summaries, classifiers) goes to a small
		// model, preferably on the main model's provider so one account and
		// one rate limit serve the session: Pando's title/summarizer model
		// when it is on that provider, else the cheapest small model there,
		// else the title/summarizer model anyway, else the main model.
		agentSmall := agentModel(config.AgentTitle, config.AgentSummarizer)
		agentSmallModel, _, agentOK := llmproxy.ResolveModel(agentSmall)
		picked := pickSmallModel(out.main, llmproxy.AvailableModels())
		switch {
		case picked != nil && modelFamily(*picked) != "" && modelFamily(*picked) == modelFamily(out.main):
			// Same family (Sonnet -> Haiku) keeps Claude Code's
			// background requests on a model it knows.
			out.small = *picked
		case agentOK && agentSmallModel.Provider == out.main.Provider:
			out.small = agentSmallModel
		case picked != nil:
			out.small = *picked
		case agentOK:
			out.small = agentSmallModel
		default:
			out.small = out.main
		}
	} else if out.small, err = resolveOr(smallID, out.main); err != nil {
		return out, err
	}
	if subID != "" {
		if out.subagent, err = resolveOr(subID, out.main); err != nil {
			return out, err
		}
	}
	return out, nil
}

// smallModelMarkers name the small tier of each model family, in the order
// tried for a main model of that family.
var smallModelMarkers = map[string][]string{
	"claude": {"haiku"},
	"gemini": {"flash-lite", "flash"},
	"gpt":    {"mini", "nano"},
	"":       {"haiku", "mini", "flash", "nano", "lite", "small"},
}

// modelFamily returns the smallModelMarkers family of m, or "".
func modelFamily(m models.Model) string {
	name := strings.ToLower(string(m.ID) + " " + m.Name)
	for _, f := range []string{"claude", "gemini", "gpt"} {
		if strings.Contains(name, f) {
			return f
		}
	}
	return ""
}

// pickSmallModel returns a small model on main's provider for Claude Code's
// Haiku tier, or nil. Models of main's family win, then cheaper ones, then
// the newest-looking ID.
func pickSmallModel(main models.Model, all []models.Model) *models.Model {
	lower := func(m models.Model) string { return strings.ToLower(string(m.ID) + " " + m.Name) }
	family := modelFamily(main)
	excluded := []string{"embed", "image", "tts", "audio", "realtime", "transcribe", "search", "vision-preview"}
	var best *models.Model
	bestRank := 0
	for i := range all {
		m := all[i]
		if m.Provider != main.Provider || m.ID == main.ID {
			continue
		}
		name := lower(m)
		skip := false
		for _, x := range excluded {
			if strings.Contains(name, x) {
				skip = true
			}
		}
		if skip {
			continue
		}
		// "gemini" contains "mini": hide it before matching size markers.
		sized := strings.ReplaceAll(name, "gemini", "gmn")
		rank := 0
		if family != "" && strings.Contains(name, family) {
			for j, marker := range smallModelMarkers[family] {
				if strings.Contains(sized, marker) {
					rank = 100 - j
					break
				}
			}
		}
		if rank == 0 {
			for j, marker := range smallModelMarkers[""] {
				if strings.Contains(sized, marker) {
					rank = 50 - j
					break
				}
			}
		}
		if rank == 0 {
			continue
		}
		if best == nil || rank > bestRank ||
			(rank == bestRank && cheaper(m, *best)) ||
			(rank == bestRank && !cheaper(*best, m) && m.ID > best.ID) {
			best, bestRank = &all[i], rank
		}
	}
	return best
}

// cheaper reports whether a has a known input price below b's (an unknown,
// zero price never wins).
func cheaper(a, b models.Model) bool {
	return a.CostPer1MIn > 0 && (b.CostPer1MIn == 0 || a.CostPer1MIn < b.CostPer1MIn)
}

// promptModel shows a numbered model list on stderr and reads a choice.
// Enter keeps def; a non-number filters the list by substring.
func promptModel(all []models.Model, def string) (string, error) {
	if len(all) == 0 {
		if def != "" {
			return def, nil
		}
		return "", errors.New("no models available from the configured providers")
	}
	in := bufio.NewReader(os.Stdin)
	list := all
	for {
		fmt.Fprintln(os.Stderr, "Models available through Pando:")
		for i, m := range list {
			mark := " "
			if string(m.ID) == def {
				mark = "*"
			}
			fmt.Fprintf(os.Stderr, "%s %3d) %s\n", mark, i+1, m.ID)
		}
		prompt := "Choose a number, or type text to filter"
		if def != "" {
			prompt += fmt.Sprintf(" [Enter = %s]", def)
		}
		fmt.Fprint(os.Stderr, prompt+": ")
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			return "", fmt.Errorf("model selection aborted: %w", err)
		}
		line = strings.TrimSpace(line)
		if line == "" {
			if def != "" {
				return def, nil
			}
			list = all
			continue
		}
		if n, convErr := strconv.Atoi(line); convErr == nil {
			if n >= 1 && n <= len(list) {
				return string(list[n-1].ID), nil
			}
			fmt.Fprintln(os.Stderr, "out of range")
			continue
		}
		var filtered []models.Model
		for _, m := range all {
			if strings.Contains(strings.ToLower(string(m.ID)), strings.ToLower(line)) {
				filtered = append(filtered, m)
			}
		}
		if len(filtered) == 0 {
			fmt.Fprintln(os.Stderr, "no model matches", strconv.Quote(line))
			list = all
			continue
		}
		list = filtered
	}
}

// claudeLaunchEnv builds the Claude Code environment for a proxy at baseURL.
func claudeLaunchEnv(baseURL, token string, picked claudeLaunchModels, passthrough bool) map[string]string {
	env := map[string]string{
		"ANTHROPIC_BASE_URL":   baseURL,
		"ANTHROPIC_AUTH_TOKEN": token,
		// An inherited ANTHROPIC_API_KEY would be sent as x-api-key and trigger
		// Claude Code's key-approval prompt; the proxy token is the credential.
		"ANTHROPIC_API_KEY": "",
		"ANTHROPIC_MODEL":   string(picked.main.ID),
		// Lists the proxy's Claude models in /model.
		"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY": "1",
		// Labels requests (main, subagent, compaction, auxiliary) so the proxy
		// bills Copilot premium requests only for real user turns.
		"CLAUDE_CODE_GATEWAY_HINT_HEADERS": "1",
	}
	tier := func(name string, m models.Model) {
		prefix := "ANTHROPIC_DEFAULT_" + name + "_MODEL"
		env[prefix] = string(m.ID)
		if m.Name != "" {
			env[prefix+"_NAME"] = m.Name
		}
		env[prefix+"_DESCRIPTION"] = "Pando: " + string(m.Provider)
		if m.CanReason {
			env[prefix+"_SUPPORTED_CAPABILITIES"] = "effort,thinking"
		}
	}
	tier("OPUS", picked.opus)
	tier("SONNET", picked.main)
	tier("HAIKU", picked.small)
	if picked.subagent.ID != "" {
		env["CLAUDE_CODE_SUBAGENT_MODEL"] = string(picked.subagent.ID)
	}

	// Pando ids are unknown to Claude Code, which would assume a 1M window.
	if cw := picked.main.ContextWindow; cw > 0 {
		env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] = strconv.FormatInt(cw, 10)
		if cw >= 100000 {
			env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = strconv.FormatInt(cw, 10)
		}
	}
	if mt := picked.main.DefaultMaxTokens; mt > 0 {
		env["CLAUDE_CODE_MAX_OUTPUT_TOKENS"] = strconv.FormatInt(mt, 10)
	}
	if picked.main.CanReason {
		env["CLAUDE_CODE_ALWAYS_ENABLE_EFFORT"] = "1"
	}

	// Only the real Anthropic API accepts Claude Code's pre-release betas and
	// paired body fields; Copilot, Ollama and translated providers reject them.
	native := false
	if passthrough {
		if up, ok := provider.NativeAnthropicUpstream(picked.mainAccount, picked.main); ok && up.Kind == provider.AnthropicUpstreamAnthropic {
			native = true
		}
	}
	if !native {
		env["CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS"] = "1"
	}
	return env
}

// mergeEnv overrides base with extra (keys compared case-sensitively).
func mergeEnv(base []string, extra map[string]string) []string {
	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := extra[k]; ok {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}

// claudeSettingsConflicts reports Claude Code settings that override the
// launch environment (settings.json "env" wins over the process environment).
func claudeSettingsConflicts(cwd string) []string {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".claude")
		}
	}
	files := []string{
		filepath.Join(dir, "settings.json"),
		filepath.Join(cwd, ".claude", "settings.json"),
		filepath.Join(cwd, ".claude", "settings.local.json"),
	}
	var warnings []string
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var s struct {
			Env          map[string]any `json:"env"`
			APIKeyHelper string         `json:"apiKeyHelper"`
		}
		if json.Unmarshal(data, &s) != nil {
			continue
		}
		var keys []string
		for k := range s.Env {
			if strings.HasPrefix(k, "ANTHROPIC_") || k == "CLAUDE_CODE_SUBAGENT_MODEL" || strings.HasPrefix(k, "CLAUDE_CODE_USE_") {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			warnings = append(warnings, fmt.Sprintf("%s sets %s, which override(s) the proxy settings", f, strings.Join(keys, ", ")))
		}
		if s.APIKeyHelper != "" {
			warnings = append(warnings, fmt.Sprintf("%s sets apiKeyHelper; its key replaces the proxy token and requests will fail with 401", f))
		}
	}
	return warnings
}

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "pando-" + hex.EncodeToString(b), nil
}
