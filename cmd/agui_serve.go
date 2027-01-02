package cmd

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/digiogithub/pando/internal/agui"
	"github.com/digiogithub/pando/internal/app"
	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/db"
	"github.com/digiogithub/pando/internal/logging"
	"github.com/digiogithub/pando/internal/tlsutil"
	"github.com/digiogithub/pando/pkg/product"
	"github.com/spf13/cobra"
)

// aguiServeCmd is the strongest of the three AG-UI deployment shapes: a process
// that serves the AG-UI protocol and nothing else. No Web-UI, no REST API, no
// static assets, no IPC bus — a browser origin that reaches this process can
// only drive the agents listed in --agent.
var aguiServeCmd = &cobra.Command{
	Use:   "agui-serve",
	Short: "Serve the AG-UI protocol (CopilotKit and other Generative-UI frontends)",
	Long: `Start a dedicated AG-UI protocol server.

AG-UI (https://docs.ag-ui.com) is the wire contract CopilotKit and other
Generative-UI frontends speak. This command exposes Pando agents over it in a
process of their own, which is the recommended shape for anything a browser
reaches: the Web-UI API, the session endpoints and the static UI are simply not
served here.

The bearer token is resolved in this order: --token, then --token-file, then
the PANDO_AGUI_TOKEN environment variable, then a token stored from an
earlier start under the global config directory (~/.config/pando/agui-token
by default), then a freshly generated one persisted there for next time. Only
the generated case prints the token itself on startup, since it is the only
one the operator has no other way to learn; an explicitly supplied token is
never printed or logged, and neither is a token read back from the stored
file -- only its path is. --no-token disables bearer-token authentication
entirely. Use --print-token to read the stored token back later without
starting the server.`,
	Example: `
  # Serve the coder agent for a Next.js app running on localhost:3000
  pando agui-serve --port 8090 --allow-origin http://localhost:3000

  # Serve the coder agent with a persona injected into every run's prompt
  pando agui-serve --port 8090 --allow-origin http://localhost:3000 --persona perfumer

  # Serve a different project directory, reading the token from the
  # environment -- e.g. a systemd unit's EnvironmentFile, never logged and
  # never visible in "ps"
  PANDO_AGUI_TOKEN="$(cat /run/secrets/agui-token)" pando agui-serve --cwd /path/to/project

  # Read the token from a file directly, e.g. a container secret mount
  pando agui-serve --cwd /path/to/project --token-file /run/secrets/agui-token

  # Read back a previously generated and stored token, without starting the server
  pando agui-serve --print-token

  # Plain HTTP (only sane behind a reverse proxy that terminates TLS)
  pando agui-serve --no-tls`,
	RunE: runAGUIServe,
}

func runAGUIServe(cmd *cobra.Command, _ []string) error {
	if printToken, _ := cmd.Flags().GetBool("print-token"); printToken {
		// --print-token is consumed by scripts: its only output on success is
		// the token on stdout, so a failure must be one error line and not the
		// command's whole usage text dumped after it.
		cmd.SilenceUsage = true
		return printStoredListenerToken(aguiTokenKind)
	}

	host, _ := cmd.Flags().GetString("host")
	port, _ := cmd.Flags().GetInt("port")
	cwdFlag, _ := cmd.Flags().GetString("cwd")
	debug, _ := cmd.Flags().GetBool("debug")
	origins, _ := cmd.Flags().GetStringArray("allow-origin")
	agents, _ := cmd.Flags().GetStringArray("agent")
	token, _ := cmd.Flags().GetString("token")
	tokenFile, _ := cmd.Flags().GetString("token-file")
	noToken, _ := cmd.Flags().GetBool("no-token")
	noTLS, _ := cmd.Flags().GetBool("no-tls")
	tlsCert, _ := cmd.Flags().GetString("tls-cert")
	tlsKey, _ := cmd.Flags().GetString("tls-key")
	autoApprove, _ := cmd.Flags().GetBool("auto-approve")
	persona, _ := cmd.Flags().GetString("persona")

	cwd, err := resolveWorkingDir(cwdFlag)
	if err != nil {
		return err
	}
	if _, err := config.Load(cwd, debug, ""); err != nil {
		return err
	}
	if err := checkProjectTrust(false); err != nil {
		return err
	}

	cfg := config.Get()
	if cfg == nil {
		return fmt.Errorf("configuration was not loaded")
	}
	// This command IS the AG-UI surface, so the config gate is implied. Flags
	// win over the file, which only supplies the values the user did not pass.
	cfg.AGUI.Enabled = true
	cfg.AGUI.Port = port
	cfg.AGUI.Host = host
	if len(origins) > 0 {
		cfg.AGUI.AllowedOrigins = origins
	}
	if len(agents) > 0 {
		cfg.AGUI.Agents = agents
	}
	if persona != "" {
		cfg.AGUI.Persona = persona
	}
	if cmd.Flags().Changed("auto-approve") {
		cfg.AGUI.AutoApprove = autoApprove
	}
	cfg.AGUI.RequireToken = !noToken

	var generatedToken bool
	var explicitToken bool
	if !noToken {
		envToken, envSet := os.LookupEnv("PANDO_AGUI_TOKEN")
		flagSet := cmd.Flags().Changed("token")
		fileSet := cmd.Flags().Changed("token-file")
		explicitToken = flagSet || fileSet || envSet
		resolved, generated, terr := resolveAGUIToken(
			token, flagSet,
			tokenFile, fileSet,
			envToken, envSet,
		)
		if terr != nil {
			return terr
		}
		token, generatedToken = resolved, generated
	}
	if noToken {
		logging.Warn("AG-UI server started without a token: any local process can drive the agent")
	}
	if len(cfg.AGUI.AllowedOrigins) == 0 {
		logging.Warn("AG-UI server has no allowed origins: browsers will be refused, only server-side clients can connect")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn, err := db.Connect()
	if err != nil {
		return err
	}
	defer conn.Close()

	pandoApp, err := app.New(ctx, conn, app.AppOptions{StartupMode: "agui"})
	if err != nil {
		return fmt.Errorf("failed to initialize app: %w", err)
	}
	cfg = config.Get() // an extension may have changed it since it was loaded

	defer pandoApp.Shutdown()

	if !noTLS && (tlsCert == "" || tlsKey == "") {
		dataDir := cfg.Data.Directory
		if dataDir == "" {
			dataDir = product.DirName()
		}
		certPaths, certErr := tlsutil.EnsureCert(config.TLSCertDir(dataDir))
		if certErr != nil {
			return fmt.Errorf("failed to ensure TLS certificate: %w", certErr)
		}
		tlsCert, tlsKey = certPaths.CertFile, certPaths.KeyFile
	}
	if noTLS {
		tlsCert, tlsKey = "", ""
	}

	aguiRuntimeCfg := agui.ConfigFromApp(cfg.AGUI)
	runtime, err := agui.New(agui.Deps{
		Sessions:     pandoApp.Sessions,
		Messages:     pandoApp.Messages,
		History:      pandoApp.History,
		Skills:       pandoApp.SkillManager,
		Gateway:      pandoApp.MCPGateway,
		Orchestrator: pandoApp.MesnadaOrchestrator,
		Remembrances: pandoApp.Remembrances,
		LSP:          pandoApp,
		DB:           conn,
		Token:        token,
	}, aguiRuntimeCfg)
	if err != nil {
		return fmt.Errorf("failed to build the AG-UI adapter: %w", err)
	}
	defer runtime.Close()

	listener, err := runtime.StartListener(agui.ListenerOptions{
		Host:     host,
		CertFile: tlsCert,
		KeyFile:  tlsKey,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Pando AG-UI server listening on %s%s\n", listener.URL(), cfg.AGUI.Path)
	fmt.Printf("Project: %s\n", cwd)
	fmt.Printf("Agents:  %v\n", cfg.AGUI.Agents)
	if cfg.AGUI.Persona != "" {
		fmt.Printf("Persona: %s\n", cfg.AGUI.Persona)
	}
	if !noToken && !explicitToken {
		// The token came from the stored file (PANDO-US-0030), whether just
		// generated or read back from an earlier start: tell the operator
		// where to find it again. An explicitly supplied token (--token,
		// --token-file or PANDO_AGUI_TOKEN) never touches this file and
		// never prints here -- the operator already knows it, since they
		// supplied it.
		if tokenPath, perr := listenerTokenFilePath(aguiTokenKind); perr == nil {
			fmt.Printf("Token file: %s\n", tokenPath)
		}
	}
	if generatedToken {
		// The only case whose token value is printed: an explicitly supplied
		// token (--token, --token-file or PANDO_AGUI_TOKEN) is never echoed
		// back anywhere, so it cannot land in a captured journal/log -- see
		// resolveAGUIToken's doc comment. A later start reads the same token
		// back from the file above instead of generating (and printing) a
		// new one.
		fmt.Printf("Token:   %s\n", token)
	}
	if len(cfg.AGUI.AllowedOrigins) > 0 {
		fmt.Printf("Origins: %v\n", cfg.AGUI.AllowedOrigins)
	}
	fmt.Println("Press Ctrl+C to stop")

	sigCtx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stopSignals()

	select {
	case <-sigCtx.Done():
		logging.Info("Shutdown signal received")
		// Draining should be visible (via GET {path}/healthz) and new runs
		// should start being rejected as early in shutdown as possible,
		// before the listener even stops accepting connections -- not only
		// once the deferred runtime.Close() below finally runs.
		runtime.StartDraining()
		// The listener is given a context derived from the same grace
		// PANDO-US-0022 gives Runtime.Close, instead of the previous
		// hardcoded 5s: a run that legitimately needs the whole grace to
		// finish must not have its response cut off by the listener alone.
		// listener.Shutdown is called here, before the deferred
		// runtime.Close() (which runs on this function's return, i.e.
		// strictly after) -- that ordering matters: Close is what actually
		// drives in-flight runs to finish or be cancelled, so it must not
		// race the listener tearing down their HTTP responses first.
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), aguiRuntimeCfg.ShutdownGrace)
		defer shutdownCancel()
		if err := listener.Shutdown(shutdownCtx); err != nil {
			logging.Debug("AG-UI listener shutdown", "error", err)
		}
		return nil
	case err := <-serveResult(listener):
		return err
	}
}

// serveResult adapts the listener's blocking Wait to a channel so the signal
// handler and a listener failure can be selected on together.
func serveResult(l *agui.Listener) <-chan error {
	out := make(chan error, 1)
	go func() { out <- l.Wait() }()
	return out
}

// resolveWorkingDir applies --cwd, mirroring what the MCP server command does.
func resolveWorkingDir(cwdFlag string) (string, error) {
	if cwdFlag == "" {
		return os.Getwd()
	}
	if err := os.Chdir(cwdFlag); err != nil {
		return "", fmt.Errorf("failed to change directory to %q: %w", cwdFlag, err)
	}
	return cwdFlag, nil
}

// resolveAGUIToken decides the bearer token agui-serve enforces, in
// precedence order: --token, then --token-file, then the PANDO_AGUI_TOKEN
// environment variable, then a token stored from an earlier start (see
// resolveStoredOrGeneratedListenerToken), then a freshly generated one
// persisted for next time (PANDO-US-0030). generated reports whether the
// last case fired -- the only one safe to print to stdout (see
// runAGUIServe): an explicitly supplied token must never be echoed back to a
// terminal or log that might be captured into a journal or CI artifact, and
// neither must a token read back from the stored file.
//
// Each explicit source is identified by *Set, not merely by its value being
// non-empty, so an operator who explicitly points --token-file at an empty
// secrets file (or sets PANDO_AGUI_TOKEN="" in an EnvironmentFile) gets a
// startup error instead of silently falling through to a generated token --
// a systemd unit with a misconfigured secret must fail loudly, not start
// unauthenticated under a token nobody wrote down. Only once every explicit
// source is ruled out does this fall through to the stored/generated tail,
// so an explicitly configured token always wins over the stored file and is
// never written to it.
func resolveAGUIToken(flagToken string, flagSet bool, tokenFile string, tokenFileSet bool, envToken string, envSet bool) (token string, generated bool, err error) {
	if flagSet {
		if flagToken == "" {
			return "", false, fmt.Errorf("--token was given but empty")
		}
		return flagToken, false, nil
	}
	if tokenFileSet {
		data, rerr := os.ReadFile(tokenFile)
		if rerr != nil {
			return "", false, fmt.Errorf("failed to read --token-file %q: %w", tokenFile, rerr)
		}
		fileToken := strings.TrimSpace(string(data))
		if fileToken == "" {
			return "", false, fmt.Errorf("--token-file %q is empty", tokenFile)
		}
		return fileToken, false, nil
	}
	if envSet {
		if envToken == "" {
			return "", false, fmt.Errorf("PANDO_AGUI_TOKEN is set but empty")
		}
		return envToken, false, nil
	}
	return resolveStoredOrGeneratedListenerToken(aguiTokenKind)
}

func init() {
	rootCmd.AddCommand(aguiServeCmd)

	aguiServeCmd.Flags().String("host", "localhost", "Host to bind to")
	aguiServeCmd.Flags().Int("port", 8090, "Port to listen on")
	aguiServeCmd.Flags().String("cwd", "", "Project directory to serve (defaults to the current one)")
	aguiServeCmd.Flags().Bool("debug", false, "Enable debug logging")
	aguiServeCmd.Flags().StringArray("allow-origin", nil, "Browser origin allowed to connect (repeatable)")
	aguiServeCmd.Flags().StringArray("agent", nil, "Agent exposed over AG-UI (repeatable, defaults to the configured list)")
	aguiServeCmd.Flags().String("persona", "", "Persona injected into every run's system prompt (per-session override; must be a loaded persona)")
	aguiServeCmd.Flags().String("token", "", "Bearer token clients must present (highest precedence; see --token-file and PANDO_AGUI_TOKEN; generated and printed once when none of the three is given)")
	aguiServeCmd.Flags().String("token-file", "", "Path to a file containing the bearer token (trailing whitespace/newline trimmed; used when --token is not given)")
	aguiServeCmd.Flags().Bool("no-token", false, "Disable bearer-token authentication")
	aguiServeCmd.Flags().Bool("no-tls", false, "Serve plain HTTP instead of TLS")
	aguiServeCmd.Flags().String("tls-cert", "", "Path to a TLS certificate file (auto-generated if omitted)")
	aguiServeCmd.Flags().String("tls-key", "", "Path to a TLS private key file (auto-generated if omitted)")
	aguiServeCmd.Flags().Bool("auto-approve", false, "Approve tool permissions without asking the client")
	aguiServeCmd.Flags().Bool("print-token", false, "Print the stored AG-UI listener token (if any) to stdout and exit, without starting the server")
}
