package cmd

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	"github.com/digiogithub/pando/internal/llm/models"
	"github.com/digiogithub/pando/internal/llm/provider"
	"github.com/digiogithub/pando/internal/llmproxy"
	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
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

  # Print the environment for a separately started "pando llm-proxy"
  pando launch claude --model ollama.qwen3-coder --print-env`,
	RunE: runLaunchClaude,
}

func init() {
	rootCmd.AddCommand(launchCmd)
	launchCmd.AddCommand(launchClaudeCmd)
	f := launchClaudeCmd.Flags()
	f.String("model", "", "Main model (Sonnet tier and the session default)")
	f.String("opus-model", "", "Model for the Opus tier (default: --model)")
	f.String("small-model", "", "Model for the Haiku tier and background work (default: Pando's title/summarizer model, else --model)")
	f.String("subagent-model", "", "Model for Claude Code subagents (default: Claude Code's choice)")
	f.Bool("yes", false, "Never prompt; use --model or Pando's coder model")
	f.Int("port", 0, "Proxy port (0 picks a free port)")
	f.Bool("no-passthrough", false, "Translate every request instead of forwarding to native Messages APIs")
	f.Bool("print-env", false, "Print the environment as shell exports for a running `pando llm-proxy` and exit")
	f.String("api-key", "", "With --print-env: the --api-key of the running proxy")
	f.Bool("debug", false, "Enable debug logging")
}

type claudeLaunchModels struct {
	main, opus, small, subagent models.Model
	mainAccount                 config.ProviderAccount
}

func runLaunchClaude(cmd *cobra.Command, args []string) error {
	flags := cmd.Flags()
	debug, _ := flags.GetBool("debug")
	yes, _ := flags.GetBool("yes")
	printEnv, _ := flags.GetBool("print-env")
	port, _ := flags.GetInt("port")
	noPassthrough, _ := flags.GetBool("no-passthrough")

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	cfg, err := config.Load(cwd, debug, "")
	if err != nil {
		return err
	}

	claudeBin := ""
	if !printEnv {
		if claudeBin, err = exec.LookPath("claude"); err != nil {
			return errors.New("claude not found in PATH; install Claude Code first (https://code.claude.com)")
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
		env := claudeLaunchEnv(fmt.Sprintf("http://localhost:%d", port), apiKey, picked, !noPassthrough)
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("export %s=%s\n", k, strconv.Quote(env[k]))
		}
		return nil
	}

	token, err := randomToken()
	if err != nil {
		return err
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
		return fmt.Errorf("start proxy: %w", err)
	}
	go func() { _ = server.Serve(ln) }()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}()
	baseURL := "http://" + ln.Addr().(*net.TCPAddr).AddrPort().String()

	for _, w := range claudeSettingsConflicts(cwd) {
		fmt.Fprintln(os.Stderr, "pando: warning:", w)
	}
	fmt.Fprintf(os.Stderr, "pando: Claude Code -> %s via %s (proxy %s)\n", picked.main.ID, picked.mainAccount.Type, baseURL)

	env := claudeLaunchEnv(baseURL, token, picked, !noPassthrough)
	child := exec.Command(claudeBin, args...)
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	child.Env = mergeEnv(os.Environ(), env)

	// The terminal delivers Ctrl+C to Claude Code too; Pando must outlive it to
	// keep serving the proxy, and forwards termination requests.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sigs)

	if err := child.Start(); err != nil {
		return fmt.Errorf("start claude: %w", err)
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
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = server.Shutdown(ctx)
		cancel()
		os.Exit(exitErr.ExitCode())
	}
	return waitErr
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
		smallID = agentModel(config.AgentTitle, config.AgentSummarizer)
		if _, _, ok := llmproxy.ResolveModel(smallID); !ok {
			smallID = ""
		}
	}
	if out.small, err = resolveOr(smallID, out.main); err != nil {
		return out, err
	}
	if subID != "" {
		if out.subagent, err = resolveOr(subID, out.main); err != nil {
			return out, err
		}
	}
	return out, nil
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
