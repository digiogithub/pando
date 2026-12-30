package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

// pando mcp config prints the snippet a client needs to use Pando's tools over
// MCP, either by launching `pando mcp-server` on stdio or by connecting to a
// running Pando's /api/v1/mcp. It never prints the API token: the snippet
// reads it from PANDO_TOKEN, and the help says where to get it.
var mcpConfigCmd = &cobra.Command{
	Use:   "config",
	Short: "Print the MCP client configuration for using Pando's tools",
	Long: `Print the configuration an MCP client needs to use Pando's tools.

  --client claude    Claude Code (.mcp.json / "claude mcp add-json")
  --client codex     Codex (~/.codex/config.toml)
  --client opencode  opencode (opencode.json)
  --client generic   the common {"mcpServers": {...}} JSON

By default the snippet launches "pando mcp-server" on stdio. With --url it
connects to a running Pando instead (pando serve/app/desktop serve MCP at
/api/v1/mcp); the client then sends "Authorization: Bearer $PANDO_TOKEN".
On a loopback bind the token is at GET <url>/api/v1/token.`,
	Example: `  pando mcp config --client claude --profile readonly
  pando mcp config --client opencode --compact
  pando mcp config --client generic --url https://localhost:8765`,
	RunE: func(cmd *cobra.Command, _ []string) error {
		client, _ := cmd.Flags().GetString("client")
		opts := mcpConfigOptions{}
		opts.url, _ = cmd.Flags().GetString("url")
		opts.profile, _ = cmd.Flags().GetString("profile")
		opts.permissions, _ = cmd.Flags().GetString("permissions")
		opts.compact, _ = cmd.Flags().GetBool("compact")
		opts.fileWrite, _ = cmd.Flags().GetBool("file-tools-write")
		opts.systemExec, _ = cmd.Flags().GetBool("system-exec")
		opts.name, _ = cmd.Flags().GetString("name")
		return writeMCPClientConfig(cmd.OutOrStdout(), client, opts)
	},
}

func init() {
	mcpCmd.AddCommand(mcpConfigCmd)
	f := mcpConfigCmd.Flags()
	f.String("client", "generic", "Client: claude, codex, opencode or generic")
	f.String("url", "", "Base URL of a running Pando (e.g. https://localhost:8765); empty launches pando mcp-server on stdio")
	f.String("name", "pando", "Server name in the client configuration")
	f.String("profile", "", "Tool profile for the stdio server: coder, readonly or research")
	f.String("permissions", "", "Permissions mode for the stdio server: ask, auto or deny")
	f.Bool("compact", false, "Compact mode: three meta-tools instead of the whole catalog")
	f.Bool("file-tools-write", false, "Stdio server: also expose view/glob/grep/ls and write/edit/patch")
	f.Bool("system-exec", false, "Stdio server: also expose bash")
}

type mcpConfigOptions struct {
	url, name, profile, permissions string
	compact, fileWrite, systemExec  bool
}

// stdioArgs are the pando mcp-server arguments for a stdio client.
func (o mcpConfigOptions) stdioArgs() []string {
	args := []string{"mcp-server", "--no-http"}
	if o.profile != "" {
		args = append(args, "--profile", o.profile)
	}
	if o.permissions != "" {
		args = append(args, "--permissions", o.permissions)
	}
	if o.compact {
		args = append(args, "--compact")
	}
	if o.fileWrite {
		args = append(args, "--file-tools-write")
	}
	if o.systemExec {
		args = append(args, "--system-exec")
	}
	return args
}

func (o mcpConfigOptions) endpoint() string {
	return strings.TrimRight(o.url, "/") + "/api/v1/mcp"
}

// httpHeaders: compact mode on a running instance is chosen per request.
func (o mcpConfigOptions) httpHeaders(tokenRef string) map[string]string {
	h := map[string]string{"Authorization": "Bearer " + tokenRef}
	if o.compact {
		h["X-Pando-Tools"] = "compact"
	}
	return h
}

func writeMCPClientConfig(w io.Writer, client string, o mcpConfigOptions) error {
	if o.name == "" {
		o.name = "pando"
	}
	if o.url != "" && (o.profile != "" || o.permissions != "" || o.fileWrite || o.systemExec) {
		return fmt.Errorf("--profile, --permissions, --file-tools-write and --system-exec apply to the stdio server; a running Pando takes them from its [MCPServer] settings")
	}
	var out any
	switch strings.ToLower(client) {
	case "claude", "generic":
		var server map[string]any
		if o.url != "" {
			server = map[string]any{"type": "http", "url": o.endpoint(), "headers": o.httpHeaders("${PANDO_TOKEN}")}
		} else {
			server = map[string]any{"command": "pando", "args": o.stdioArgs()}
		}
		out = map[string]any{"mcpServers": map[string]any{o.name: server}}
	case "opencode":
		var server map[string]any
		if o.url != "" {
			server = map[string]any{"type": "remote", "url": o.endpoint(), "headers": o.httpHeaders("{env:PANDO_TOKEN}"), "enabled": true}
		} else {
			server = map[string]any{"type": "local", "command": append([]string{"pando"}, o.stdioArgs()...), "enabled": true}
		}
		out = map[string]any{"$schema": "https://opencode.ai/config.json", "mcp": map[string]any{o.name: server}}
	case "codex":
		var b strings.Builder
		fmt.Fprintf(&b, "[mcp_servers.%s]\n", o.name)
		if o.url != "" {
			fmt.Fprintf(&b, "url = %q\nbearer_token_env_var = \"PANDO_TOKEN\"\n", o.endpoint())
			if o.compact {
				b.WriteString("http_headers = { \"X-Pando-Tools\" = \"compact\" }\n")
			}
		} else {
			quoted := make([]string, 0, len(o.stdioArgs()))
			for _, a := range o.stdioArgs() {
				quoted = append(quoted, fmt.Sprintf("%q", a))
			}
			fmt.Fprintf(&b, "command = \"pando\"\nargs = [%s]\n", strings.Join(quoted, ", "))
		}
		_, err := io.WriteString(w, b.String())
		return err
	default:
		return fmt.Errorf("unknown client %q (want claude, codex, opencode or generic)", client)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(out)
}
