package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/internal/llm/models"
)

// JSONSchemaType represents a JSON Schema type
type JSONSchemaType struct {
	Type                 string           `json:"type,omitempty"`
	Description          string           `json:"description,omitempty"`
	Properties           map[string]any   `json:"properties,omitempty"`
	Required             []string         `json:"required,omitempty"`
	AdditionalProperties any              `json:"additionalProperties,omitempty"`
	Enum                 []any            `json:"enum,omitempty"`
	Items                map[string]any   `json:"items,omitempty"`
	OneOf                []map[string]any `json:"oneOf,omitempty"`
	AnyOf                []map[string]any `json:"anyOf,omitempty"`
	Default              any              `json:"default,omitempty"`
}

func main() {
	schema := generateSchema()

	// Pretty print the schema
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(schema); err != nil {
		fmt.Fprintf(os.Stderr, "Error encoding schema: %v\n", err)
		os.Exit(1)
	}
}

func generateSchema() map[string]any {
	schema := map[string]any{
		"$schema":     "http://json-schema.org/draft-07/schema#",
		"title":       "Pando Configuration",
		"description": "Configuration schema for the Pando application",
		"type":        "object",
		"properties":  map[string]any{},
	}

	// Add Data configuration
	schema["properties"].(map[string]any)["data"] = map[string]any{
		"type":        "object",
		"description": "Storage configuration",
		"properties": map[string]any{
			"directory": map[string]any{
				"type":        "string",
				"description": "Directory where application data is stored",
				"default":     ".pando",
			},
		},
		"required": []string{"directory"},
	}

	// Add working directory
	schema["properties"].(map[string]any)["wd"] = map[string]any{
		"type":        "string",
		"description": "Working directory for the application",
	}

	// Add debug flags
	schema["properties"].(map[string]any)["debug"] = map[string]any{
		"type":        "boolean",
		"description": "Enable debug mode",
		"default":     false,
	}

	schema["properties"].(map[string]any)["debugLSP"] = map[string]any{
		"type":        "boolean",
		"description": "Enable LSP debug mode",
		"default":     false,
	}

	schema["properties"].(map[string]any)["contextPaths"] = map[string]any{
		"type":        "array",
		"description": "Context paths for the application",
		"items": map[string]any{
			"type": "string",
		},
		"default": []string{
			".github/copilot-instructions.md",
			".cursorrules",
			".cursor/rules/",
			"AGENTS.md",
			"PANDO.md",
			"CLAUDE.md",
			"CLAUDE.local.md",
			"pando.md",
			"pando.local.md",
			"Pando.md",
			"Pando.local.md",
			"PANDO.local.md",
		},
	}

	schema["properties"].(map[string]any)["skills"] = map[string]any{
		"type":        "object",
		"description": "Skill discovery and prompt injection configuration",
		"properties": map[string]any{
			"enabled": map[string]any{
				"type":        "boolean",
				"description": "Enable skills support",
				"default":     true,
			},
			"paths": map[string]any{
				"type":        "array",
				"description": "Additional skill search paths",
				"items": map[string]any{
					"type": "string",
				},
			},
		},
	}

	schema["properties"].(map[string]any)["tui"] = map[string]any{
		"type":        "object",
		"description": "Terminal User Interface configuration",
		"properties": map[string]any{
			"theme": map[string]any{
				"type":        "string",
				"description": "TUI theme name",
				"default":     "pando",
				"enum": []string{
					"pando",
					"catppuccin",
					"dracula",
					"flexoki",
					"gruvbox",
					"monokai",
					"onedark",
					"tokyonight",
					"tron",
				},
			},
		},
	}

	schema["properties"].(map[string]any)["permissions"] = map[string]any{
		"type":        "object",
		"description": "Runtime permissions behavior",
		"properties": map[string]any{
			"autoApproveTools": map[string]any{
				"type":        "boolean",
				"description": "Automatically approve tool-driven file changes in local interactive sessions",
				"default":     false,
			},
		},
	}

	schema["properties"].(map[string]any)["mesnada"] = map[string]any{
		"type":        "object",
		"description": "Mesnada integration configuration",
		"properties": map[string]any{
			"enabled": map[string]any{
				"type":        "boolean",
				"description": "Enable Mesnada integration",
				"default":     false,
			},
			"server": map[string]any{
				"type":        "object",
				"description": "Mesnada HTTP server configuration",
				"properties": map[string]any{
					"host": map[string]any{
						"type":        "string",
						"description": "Mesnada server host",
						"default":     "127.0.0.1",
					},
					"port": map[string]any{
						"type":        "integer",
						"description": "Mesnada server port",
						"default":     9767,
					},
				},
			},
			"orchestrator": map[string]any{
				"type":        "object",
				"description": "Mesnada orchestrator configuration",
				"properties": map[string]any{
					"storePath": map[string]any{
						"type":        "string",
						"description": "Path to the Mesnada task store",
					},
					"logDir": map[string]any{
						"type":        "string",
						"description": "Directory for Mesnada task logs",
					},
					"maxParallel": map[string]any{
						"type":        "integer",
						"description": "Maximum number of parallel Mesnada tasks",
						"default":     5,
					},
					"defaultEngine": map[string]any{
						"type":        "string",
						"description": "Default engine for Mesnada tasks",
						"default":     "copilot",
					},
					"defaultMcpConfig": map[string]any{
						"type":        "string",
						"description": "Default MCP config for Mesnada tasks",
					},
					"personaPath": map[string]any{
						"type":        "string",
						"description": "Path to Mesnada persona definitions",
					},
				},
			},
			"acp": map[string]any{
				"type":        "object",
				"description": "Mesnada ACP configuration",
				"properties": map[string]any{
					"enabled": map[string]any{
						"type":        "boolean",
						"description": "Enable ACP-backed Mesnada agents",
					},
					"defaultAgent": map[string]any{
						"type":        "string",
						"description": "Default ACP agent for Mesnada",
					},
					"autoPermission": map[string]any{
						"type":        "boolean",
						"description": "Automatically approve ACP permissions",
					},
				},
			},
			"tui": map[string]any{
				"type":        "object",
				"description": "Mesnada TUI configuration",
				"properties": map[string]any{
					"enabled": map[string]any{
						"type":        "boolean",
						"description": "Enable Mesnada TUI features",
						"default":     true,
					},
					"webui": map[string]any{
						"type":        "boolean",
						"description": "Enable the Mesnada web UI",
						"default":     true,
					},
				},
			},
		},
	}

	// Add MCP servers
	schema["properties"].(map[string]any)["mcpServers"] = map[string]any{
		"type":        "object",
		"description": "Model Control Protocol server configurations",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "MCP server configuration",
			"properties": map[string]any{
				"command": map[string]any{
					"type":        "string",
					"description": "Command to execute for the MCP server",
				},
				"sandbox": map[string]any{
					"type":        "boolean",
					"description": "Run this stdio MCP server inside the host command sandbox even when sandbox.extendTo does not include \"mcp\". Ignored by sse and streamable-http servers.",
				},
				"env": map[string]any{
					"type":        "array",
					"description": "Environment variables for the MCP server",
					"items": map[string]any{
						"type": "string",
					},
				},
				"args": map[string]any{
					"type":        "array",
					"description": "Command arguments for the MCP server",
					"items": map[string]any{
						"type": "string",
					},
				},
				"type": map[string]any{
					"type":        "string",
					"description": "Type of MCP server",
					"enum":        []string{"stdio", "sse", "streamable-http"},
					"default":     "stdio",
				},
				"url": map[string]any{
					"type":        "string",
					"description": "URL for SSE and streamable-http type MCP servers",
				},
				"headers": map[string]any{
					"type":        "object",
					"description": "HTTP headers for SSE and streamable-http type MCP servers",
					"additionalProperties": map[string]any{
						"type": "string",
					},
				},
				"auth": map[string]any{
					"type":        "object",
					"description": "Authentication for SSE and streamable-http type MCP servers. Ignored by stdio servers, which take credentials from Env instead. See docs/mcp-authentication.md.",
					"properties": map[string]any{
						"type": map[string]any{
							"type":        "string",
							"description": "Authentication mechanism. \"none\" (default) sends no credentials. \"bearer\" sends 'Authorization: Bearer <Token>'. \"basic\" sends HTTP Basic auth using Username/Password. \"header\" sends Token as the raw value of a custom header named HeaderName. \"oauth\" drives the interactive OAuth 2.1 authorization-code + PKCE flow (pando mcp login). \"oauth_client_credentials\" mints a token non-interactively via the OAuth 2.1 client_credentials grant, for headless/CI use.",
							"enum":        []string{"none", "bearer", "basic", "header", "oauth", "oauth_client_credentials"},
							"default":     "none",
						},
						"token": map[string]any{
							"type":        "string",
							"description": "Bearer token or custom-header value. Required for type=bearer and type=header. Encrypted at rest with AGE.",
						},
						"username": map[string]any{
							"type":        "string",
							"description": "Username for type=basic.",
						},
						"password": map[string]any{
							"type":        "string",
							"description": "Password for type=basic. Encrypted at rest with AGE.",
						},
						"headerName": map[string]any{
							"type":        "string",
							"description": "Header name to use for type=header. Defaults to \"Authorization\" when empty.",
						},
						"oauth": map[string]any{
							"type":        "object",
							"description": "OAuth 2.1 client parameters, used by type=oauth and type=oauth_client_credentials.",
							"properties": map[string]any{
								"clientID": map[string]any{
									"type":        "string",
									"description": "Pre-registered OAuth client ID. Leave empty to let Pando perform RFC 7591 dynamic client registration (type=oauth only).",
								},
								"clientSecret": map[string]any{
									"type":        "string",
									"description": "Pre-registered OAuth client secret, when the authorization server issues one. Encrypted at rest with AGE.",
								},
								"scopes": map[string]any{
									"type":        "array",
									"description": "OAuth scopes to request.",
									"items": map[string]any{
										"type": "string",
									},
								},
								"redirectURI": map[string]any{
									"type":        "string",
									"description": "Custom redirect URI for the interactive flow (type=oauth only). Must point at a loopback host (127.0.0.1/localhost). Defaults to http://127.0.0.1:<callbackPort>/mcp/oauth/callback.",
								},
								"callbackPort": map[string]any{
									"type":        "integer",
									"description": "Local port for the interactive OAuth callback server (type=oauth only). Defaults to 19876.",
									"default":     19876,
								},
								"authServerMetadataURL": map[string]any{
									"type":        "string",
									"description": "Override the authorization server metadata (RFC 8414 / OIDC discovery) URL instead of auto-discovering it from the MCP server's protected-resource metadata (RFC 9728).",
								},
							},
						},
						"clientCert": map[string]any{
							"type":        "string",
							"description": "Path to a PEM client certificate for mutual TLS. Requires clientKey. Supports ~ and $VAR expansion.",
						},
						"clientKey": map[string]any{
							"type":        "string",
							"description": "Path to the PEM private key matching clientCert. Requires clientCert. Supports ~ and $VAR expansion.",
						},
						"clientKeyPassword": map[string]any{
							"type":        "string",
							"description": "Passphrase for an encrypted clientKey (legacy RFC 1423 PEM or PKCS#8 PBES2 with PBKDF2/scrypt and AES-CBC/DES-EDE3-CBC). Encrypted at rest with AGE.",
						},
						"caCert": map[string]any{
							"type":        "string",
							"description": "Path to a PEM CA certificate bundle to trust for this server, in addition to the system trust store. Supports ~ and $VAR expansion.",
						},
						"caCertExclusive": map[string]any{
							"type":        "boolean",
							"description": "Trust only caCert for this server instead of adding it to the system trust store. Requires caCert.",
							"default":     false,
						},
						"tlsServerName": map[string]any{
							"type":        "string",
							"description": "Override the hostname used for SNI and certificate verification, for servers reached by IP address, internal alias or tunnel. Keeps verification enabled, unlike skipTLSVerify.",
						},
						"minTLSVersion": map[string]any{
							"type":        "string",
							"enum":        []any{"1.2", "1.3"},
							"description": "Minimum TLS version to negotiate with this server. Defaults to the Go standard library minimum.",
						},
						"maxTLSVersion": map[string]any{
							"type":        "string",
							"enum":        []any{"1.2", "1.3"},
							"description": "Maximum TLS version to negotiate with this server, for middleboxes that mishandle TLS 1.3. Defaults to the Go standard library maximum.",
						},
						"skipTLSVerify": map[string]any{
							"type":        "boolean",
							"description": "Disable TLS certificate validation entirely. Insecure: only use for local development/testing against a known-trusted server.",
							"default":     false,
						},
					},
				},
			},
		},
	}

	// Add providers
	providerSchema := map[string]any{
		"type":        "object",
		"description": "LLM provider configurations",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "Provider configuration",
			"properties": map[string]any{
				"apiKey": map[string]any{
					"type":        "string",
					"description": "API key for the provider",
				},
				"disabled": map[string]any{
					"type":        "boolean",
					"description": "Whether the provider is disabled",
					"default":     false,
				},
			},
		},
	}

	// Add known providers
	knownProviders := []string{
		string(models.ProviderAnthropic),
		string(models.ProviderOpenAI),
		string(models.ProviderGemini),
		string(models.ProviderGROQ),
		string(models.ProviderOpenRouter),
		string(models.ProviderBedrock),
		string(models.ProviderAzure),
		string(models.ProviderVertexAI),
	}

	providerSchema["additionalProperties"].(map[string]any)["properties"].(map[string]any)["provider"] = map[string]any{
		"type":        "string",
		"description": "Provider type",
		"enum":        knownProviders,
	}

	schema["properties"].(map[string]any)["providers"] = providerSchema

	schema["properties"].(map[string]any)["sessionCron"] = map[string]any{
		"type":        "object",
		"description": "Session-scoped scheduled prompts (cron_create, cron_delete, cron_list, schedule_wakeup, /loop). Jobs live in memory only and fire when the session is idle. PANDO_DISABLE_SESSION_CRON=1 also turns it off",
		"properties": map[string]any{
			"enabled": map[string]any{
				"type":        "boolean",
				"description": "Register the session cron tools and the /loop command",
				"default":     true,
			},
		},
	}

	schema["properties"].(map[string]any)["agentd"] = map[string]any{
		"type":        "object",
		"description": "Native agentd messaging (send_message, list_agents, read_inbox, reply_message, agentd_ask, agentd_tasks_set, agentd_task_update) and in-process delivery of incoming messages. Active when Pando is an agentd peer: started by agentd (AGENTD_TOKEN set) or registered as an external session (agentd >= 0.27.0). PANDO_DISABLE_AGENTD=1 also turns it off",
		"properties": map[string]any{
			"enabled": map[string]any{
				"type":        "boolean",
				"description": "Native agentd messaging: tools (hiding the agentd MCP server tools they duplicate), in-process delivery and peer registration",
				"default":     true,
			},
			"registerExternal": map[string]any{
				"type":        "boolean",
				"description": "Register a Pando started by hand (TUI, WebUI, desktop, ACP from an editor) as the agentd peer pando@<project> when the daemon serves external sessions, so it can receive messages",
				"default":     true,
			},
		},
	}

	schema["properties"].(map[string]any)["voice"] = map[string]any{
		"type":        "object",
		"description": "Low-latency \"voice\" profile of the chat API",
		"properties": map[string]any{
			"model": map[string]any{
				"type":        "string",
				"description": "Model that answers voice requests that do not name one",
				"default":     string(config.DefaultVoiceModel),
			},
		},
	}

	schema["properties"].(map[string]any)["editTools"] = map[string]any{
		"type":        "string",
		"description": "Which file-editing tools are advertised to the model: auto (per model family), both, edit or patch",
		"enum":        []string{"auto", "both", "edit", "patch"},
		"default":     "auto",
	}

	schema["properties"].(map[string]any)["providerAccounts"] = map[string]any{
		"type":        "array",
		"description": "Named provider accounts",
		"items": map[string]any{
			"type":     "object",
			"required": []string{"id", "type"},
			"properties": map[string]any{
				"id":           map[string]any{"type": "string", "description": "Account identifier"},
				"displayName":  map[string]any{"type": "string"},
				"type":         map[string]any{"type": "string", "description": "Provider type (anthropic, openai, openai-compatible, ollama, ...)"},
				"apiKey":       map[string]any{"type": "string", "description": "API key or an env:NAME reference"},
				"baseUrl":      map[string]any{"type": "string"},
				"extraHeaders": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
				"disabled":     map[string]any{"type": "boolean", "default": false},
				"passthroughModels": map[string]any{
					"type":        "array",
					"description": "Model ids or path.Match patterns served without catalogue validation",
					"items":       map[string]any{"type": "string"},
				},
				"openaiResponsesApi": map[string]any{
					"type":        "boolean",
					"description": "Force the OpenAI Responses API on or off for this account (unset = automatic per model)",
				},
				"openaiVerbosity": map[string]any{
					"type":        "string",
					"description": "Responses API text verbosity (empty = provider default; off omits it)",
					"enum":        []string{"", "low", "medium", "high", "off"},
				},
				"anthropicContextManagement": map[string]any{
					"type":        "object",
					"description": "Anthropic server-side context editing (clear_tool_uses). Off by default; ignored on Bedrock",
					"properties": map[string]any{
						"enabled":            map[string]any{"type": "boolean", "default": false},
						"triggerFraction":    map[string]any{"type": "number", "description": "Context window fraction that starts clearing (default 0.70)"},
						"keepToolUses":       map[string]any{"type": "integer", "description": "Most recent tool uses kept intact (default 5)"},
						"clearAtLeastTokens": map[string]any{"type": "integer", "description": "Minimum tokens a clearing pass must free"},
						"excludeTools": map[string]any{
							"type":        "array",
							"description": "Tools whose results are never cleared (overrides the default list)",
							"items":       map[string]any{"type": "string"},
						},
					},
				},
				"anthropicCacheTtl1h": map[string]any{
					"type":        "boolean",
					"description": "Use the 1 hour prompt-cache TTL for Anthropic requests (default 5 minutes)",
					"default":     false,
				},
			},
		},
	}

	// Add agents
	agentSchema := map[string]any{
		"type":        "object",
		"description": "Agent configurations",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "Agent configuration",
			"properties": map[string]any{
				"model": map[string]any{
					"type":        "string",
					"description": "Model ID for the agent",
				},
				"maxTokens": map[string]any{
					"type":        "integer",
					"description": "Maximum tokens for the agent",
					"minimum":     1,
				},
				"reasoningEffort": map[string]any{
					"type":        "string",
					"description": "Reasoning effort for models that support it (OpenAI, Anthropic)",
					"enum":        []string{"low", "medium", "high"},
				},
				"useDecisionModel": map[string]any{
					"type":        "boolean",
					"description": "Only for the persona-selector agent: pick the persona with a model auto mode decision model, using the agent's own model as fallback",
					"default":     false,
				},
				"maxSteps": map[string]any{
					"type":        "integer",
					"description": "Cap on model requests per run (0 = unlimited for the interactive coder, 200 for non-interactive runs and other agents; negative = unlimited everywhere)",
					"default":     0,
				},
				"completionCheck": map[string]any{
					"type":        "string",
					"description": "Single end-of-run check: off, or light (one reminder when the run ends with unfinished todo items)",
					"enum":        []string{"off", "light"},
					"default":     "off",
				},
				"runEndCompactThreshold": map[string]any{
					"type":        "number",
					"description": "Context usage fraction (0.0-1.0) above which a finished run compacts in the background (0 = 0.70; negative disables)",
					"default":     0,
				},
				"elapsedNoticeMinutes": map[string]any{
					"type":        "integer",
					"description": "Add a wall-time <system-update> to long runs every N minutes (0 = off)",
					"minimum":     0,
					"default":     0,
				},
				"contextStrategy": map[string]any{
					"type":        "string",
					"description": "How compaction builds its boundary: compact (LLM summary), recall (experimental: deterministic checkpoint + verbatim tail, no summarizer call) or hybrid (lean summary + checkpoint). Empty inherits the global contextStrategy",
					"enum":        []string{"compact", "recall", "hybrid"},
					"default":     "compact",
				},
				"contextBudgetTokens": map[string]any{
					"type":        "integer",
					"description": "Absolute working-context cap in tokens: auto-compaction fires at min(autoCompactThreshold x window, this). Unset inherits the global contextBudgetTokens (default 200000); 0 disables the cap",
					"minimum":     0,
				},
				"toolResultClearing": map[string]any{
					"type":        "boolean",
					"description": "Replace old, large tool results in outgoing requests with a recovery placeholder (session_history / cache_read) once the context passes 60% of the compaction trigger. Stored messages are not changed. Unset inherits the global toolResultClearing (default true)",
				},
			},
			"required": []string{"model"},
		},
	}

	// Add model enum
	modelEnum := []string{}
	for modelID := range models.SupportedModels() {
		modelEnum = append(modelEnum, string(modelID))
	}
	sort.Strings(modelEnum) // map order is random; keep the generated file stable
	agentSchema["additionalProperties"].(map[string]any)["properties"].(map[string]any)["model"].(map[string]any)["enum"] = modelEnum

	// Add specific agent properties
	agentProperties := map[string]any{}
	knownAgents := []string{
		string(config.AgentCoder),
		string(config.AgentTask),
		string(config.AgentTitle),
		string(config.AgentFetch),
	}

	for _, agentName := range knownAgents {
		agentProperties[agentName] = map[string]any{
			"$ref": "#/definitions/agent",
		}
	}

	// Create a combined schema that allows both specific agents and additional ones
	combinedAgentSchema := map[string]any{
		"type":                 "object",
		"description":          "Agent configurations",
		"properties":           agentProperties,
		"additionalProperties": agentSchema["additionalProperties"],
	}

	schema["properties"].(map[string]any)["agents"] = combinedAgentSchema
	schema["definitions"] = map[string]any{
		"agent": agentSchema["additionalProperties"],
	}

	// Add LSP configuration
	schema["properties"].(map[string]any)["lsp"] = map[string]any{
		"type":        "object",
		"description": "Language Server Protocol configurations",
		"additionalProperties": map[string]any{
			"type":        "object",
			"description": "LSP configuration for a language",
			"properties": map[string]any{
				"disabled": map[string]any{
					"type":        "boolean",
					"description": "Whether the LSP is disabled",
					"default":     false,
				},
				"command": map[string]any{
					"type":        "string",
					"description": "Command to execute for the LSP server",
				},
				"args": map[string]any{
					"type":        "array",
					"description": "Command arguments for the LSP server",
					"items": map[string]any{
						"type": "string",
					},
				},
				"options": map[string]any{
					"type":        "object",
					"description": "Additional options for the LSP server",
				},
			},
			"required": []string{"command"},
		},
	}

	// Add host command sandbox configuration (internal/sandbox). The zero
	// value means ON: workspace-write, network allowed, bash auto-approved
	// while enforced. A project-local file may only tighten these values.
	strList := func(desc string) map[string]any {
		return map[string]any{"type": "array", "description": desc, "items": map[string]any{"type": "string"}}
	}
	schema["properties"].(map[string]any)["sandbox"] = map[string]any{
		"type":        "object",
		"description": "Host command sandbox for agent-spawned processes (bash tool, ACP terminals, skills...). On by default; a project-local config may only tighten it. PANDO_SANDBOX (off|workspace-write|read-only|strict) overrides the mode unless locked by policy.",
		"properties": map[string]any{
			"disabled": map[string]any{
				"type":        "boolean",
				"description": "Turn the sandbox off entirely",
				"default":     false,
			},
			"mode": map[string]any{
				"type":        "string",
				"description": "Sandbox profile (empty = workspace-write)",
				"enum":        []string{"", "workspace-write", "read-only", "strict", "off"},
				"default":     "workspace-write",
			},
			"network": map[string]any{
				"type":        "string",
				"description": "Child network policy (empty = allowed). read-only and strict always restrict",
				"enum":        []string{"", "allowed", "restricted"},
				"default":     "allowed",
			},
			"autoAllowBashDisabled": map[string]any{
				"type":        "boolean",
				"description": "Keep the bash permission prompt even while the sandbox is enforced",
				"default":     false,
			},
			"writableRoots": strList("Extra writable directories (absolute, ~ or relative to the workspace)"),
			"readOnlyRoots": strList("Extra readable directories for the strict mode"),
			"denyPaths":     strList("Paths denied for both read and write (globs allowed)"),
			"cacheDirsDisabled": map[string]any{
				"type":        "boolean",
				"description": "Do not keep dependency caches (Go, npm, pnpm, yarn, pip, cargo, bun, ~/.cache) writable",
				"default":     false,
			},
			"useBwrap": map[string]any{
				"type":        "string",
				"description": "Linux: use bubblewrap to enforce protected paths (empty = auto)",
				"enum":        []string{"", "auto", "always", "never"},
				"default":     "auto",
			},
			"extendTo": map[string]any{
				"type":        "array",
				"description": "Extra spawn sites to sandbox besides bash (acp-terminals and skills are always included)",
				"items":       map[string]any{"type": "string", "enum": []string{"acp-terminals", "skills", "mcp", "subagents"}},
			},
			"allowAutoEscalation": map[string]any{
				"type":        "boolean",
				"description": "Allow re-running a sandbox-denied command unsandboxed without explicit approval",
				"default":     false,
			},
			"env": map[string]any{
				"type":        "object",
				"description": "Environment scrubbing for sandboxed children",
				"properties": map[string]any{
					"inherit": map[string]any{
						"type":        "string",
						"description": "Base variable set (empty = all)",
						"enum":        []string{"", "all", "core", "none"},
						"default":     "all",
					},
					"keepSecrets": map[string]any{
						"type":        "boolean",
						"description": "Do not drop credential-looking variables (*_API_KEY, *TOKEN*, *SECRET*, *PASSWORD*...)",
						"default":     false,
					},
					"exclude": strList("Extra variable name globs to drop"),
					"keep":    strList("Variable name globs always passed through (exclude still wins)"),
				},
			},
		},
	}

	// Add ACP configuration (stdio server for editor integrations)
	schema["properties"].(map[string]any)["acp"] = map[string]any{
		"type":        "object",
		"description": "ACP (Agent Client Protocol) server configuration. Controls how Pando behaves when launched as a subprocess by editors like VS Code, Zed, or JetBrains.",
		"properties": map[string]any{
			"enabled": map[string]any{
				"type":        "boolean",
				"description": "Enable ACP server mode",
				"default":     true,
			},
			"max_sessions": map[string]any{
				"type":        "integer",
				"description": "Maximum number of concurrent ACP sessions",
				"default":     10,
				"minimum":     1,
			},
			"idle_timeout": map[string]any{
				"type":        "string",
				"description": "Duration before an idle session is cleaned up (e.g. '30m', '1h')",
				"default":     "30m",
			},
			"log_level": map[string]any{
				"type":        "string",
				"description": "Logging verbosity for the ACP server",
				"default":     "info",
				"enum":        []string{"debug", "info", "warn", "error"},
			},
			"auto_permission": map[string]any{
				"type":        "boolean",
				"description": "Automatically approve tool permission requests (for CI/batch environments)",
				"default":     false,
			},
		},
	}

	schema["properties"].(map[string]any)["projects"] = map[string]any{
		"type":        "object",
		"description": "Project workspaces and multi-project management configuration.",
		"properties": map[string]any{
			"enabled": map[string]any{
				"type":        "boolean",
				"description": "Enable the Projects feature",
				"default":     true,
			},
			"autoRestore": map[string]any{
				"type":        "boolean",
				"description": "Re-activate the last active project on startup",
				"default":     false,
			},
			"maxProjects": map[string]any{
				"type":        "integer",
				"description": "Maximum number of registered projects (0 = unlimited)",
				"default":     20,
				"minimum":     0,
			},
			"maxWebInstances": map[string]any{
				"type":        "integer",
				"description": "Maximum number of simultaneous background project WebUI children (0 = unlimited)",
				"default":     6,
				"minimum":     0,
			},
			"webStartupTimeout": map[string]any{
				"type":        "string",
				"description": "How long to wait for a background project WebUI child to become healthy (e.g. '20s', '1m')",
				"default":     "20s",
			},
		},
	}

	return schema
}
