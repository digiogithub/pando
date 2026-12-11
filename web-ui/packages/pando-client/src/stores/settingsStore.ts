import { create } from 'zustand'
import api from '../services/api'
import { localBrowserStorage } from '../services/storage'
import type { SettingsConfig, ProviderConfigItem, AgentConfigItem, ToolsConfig, BashConfig, TokenOptimizationConfig, SandboxConfig, SandboxConfigResponse } from '../types'
import { useToastStore } from './toastStore'

const LANGUAGE_KEY = 'pando_language'

function readStoredLanguage(): string {
  return localBrowserStorage.getItem(LANGUAGE_KEY) || 'en'
}

// Set once the user picks a language in this page load, so a slower server
// read never overrides that fresher choice.
let languageChosen = false

const DEFAULTS: SettingsConfig = {
  home_directory: '',
  working_directory: '',
  default_model: 'claude-sonnet-4-6',
  default_provider: 'anthropic',
  theme: 'pando-light',
  debug: false,
  log_file: '',
  auto_compact: true,
  skills_enabled: true,
  data_directory: '',
  show_hidden_files: false,
  nerd_fonts: true,
  desktop_tray_on_minimize_close: false,
  llm_cache_enabled: true,
  models_dev_enabled: true,
  image_auto_resize: true,
  image_use_files_api: false,
  output_filter_enabled: true,
  caveman_default_mode: '',
  context_strategy: 'compact',
  telemetry_enabled: false,
  telemetry_debug_id: '',
  telemetry_min_level: 'info',
  telemetry_available: false,
  evaluator_enabled: false,
  judge_model: '',
  tool_discovery_enabled: true,
  tool_discovery_mode: 'auto',
  tool_discovery_max_direct_tools: 64,
  tool_discovery_search_limit: 8,
  projects_max_web_instances: 6,
  projects_web_startup_timeout: '20s',
  delegation_enabled: false,
  delegation_inject_into_live_loop: false,
  delegation_resurrect_idle_loop: false,
  delegation_synthesize_fallback: false,
  delegation_max_resurrections: 4,
  delegation_max_depth: 3,
  delegation_allow_nested_subagents: true,
  delegation_max_concurrent: 8,
  delegation_resurrection_timeout: '10m',
  delegation_reuse_warm_instances: false,
  delegation_auto_start_warm: true,
  delegation_warm_idle_timeout: '0',
  delegation_warm_queue_depth: 0,
  delegation_allow_external_warm_targets: false,
  delegation_accept_delegations: false,
  delegation_conclusion_gate: true,
  delegation_breaker: true,
  delegation_max_task_retries: 3,
  delegation_rate_limit_cooldown: '5m',
  delegation_recent_success_window: '2m',
  delegation_event_log: true,
  delegation_event_log_max_entries: 5000,
  orchestrator_max_parallel: 5,
  orchestrator_max_per_engine: 0,
  orchestrator_claim_ttl: '2m',
  orchestrator_dispatch_interval: '10s',
  // UI-only: persisted via /api/v1/ui/preferences (see setLanguage), never
  // via /api/v1/settings.
  language: readStoredLanguage(),
}

interface SettingsStore {
  config: SettingsConfig
  original: SettingsConfig
  dirty: boolean
  loading: boolean
  saving: boolean
  error: string | null
  fetchSettings: () => Promise<void>
  updateField: <K extends keyof SettingsConfig>(key: K, value: SettingsConfig[K]) => void
  saveSettings: () => Promise<void>
  /** Applies the UI language immediately and stores it user-level (not dirty-draft). */
  setLanguage: (lang: string) => void
  /** Adopts the UI language stored server-side (user-level, port independent). */
  hydrateLanguage: () => Promise<void>
  resetSettings: () => void
  /**
   * Regenerates the remote telemetry debug id. Sent as a minimal, dedicated
   * request (`{ telemetry_regenerate_id: true }`) rather than through
   * saveSettings, so it never picks up other unsaved draft edits and the
   * one-shot flag never lands in `config`/`original` state (the server
   * doesn't echo it back either).
   */
  regenerateTelemetryId: () => Promise<void>
}

export const useSettingsStore = create<SettingsStore>((set, get) => ({
  config: { ...DEFAULTS },
  original: { ...DEFAULTS },
  dirty: false,
  loading: false,
  saving: false,
  error: null,

  fetchSettings: async () => {
    set({ loading: true, error: null })
    try {
      const data = await api.get<SettingsConfig>('/api/v1/settings')
      // language is a UI preference, not part of /api/v1/settings: keep the current one.
      const merged = { ...DEFAULTS, ...data, language: get().config.language }
      set({ config: merged, original: merged, dirty: false })
    } catch {
      // Backend may not have this endpoint yet — use defaults silently
      const language = get().config.language
      set({ config: { ...DEFAULTS, language }, original: { ...DEFAULTS, language } })
    } finally {
      set({ loading: false })
    }
  },

  updateField: (key, value) =>
    set((s) => {
      const config = { ...s.config, [key]: value }
      return { config, dirty: JSON.stringify(config) !== JSON.stringify(s.original) }
    }),

  setLanguage: (lang) => {
    languageChosen = true
    localBrowserStorage.setItem(LANGUAGE_KEY, lang)
    set((s) => ({
      config: { ...s.config, language: lang },
      original: { ...s.original, language: lang },
    }))
    // localStorage is per origin and the desktop app gets a random port each
    // launch, so the choice is also kept user-level.
    void api.put('/api/v1/ui/preferences', { language: lang }).catch(() => {})
  },

  hydrateLanguage: async () => {
    try {
      const prefs = await api.get<{ language?: string }>('/api/v1/ui/preferences')
      if (languageChosen || !prefs.language) return
      localBrowserStorage.setItem(LANGUAGE_KEY, prefs.language)
      const lang = prefs.language
      set((s) => ({
        config: { ...s.config, language: lang },
        original: { ...s.original, language: lang },
      }))
    } catch {
      // keep the local value when the server cannot answer
    }
  },

  saveSettings: async () => {
    set({ saving: true, error: null })
    try {
      // language is persisted through UI preferences, not /api/v1/settings.
      const { language: _language, ...payload } = get().config
      void _language
      const data = await api.put<SettingsConfig>('/api/v1/settings', payload)
      set((s) => {
        // Merge the server-authoritative telemetry fields back in: enabling
        // telemetry generates a debug id server-side, and the PUT response
        // is the only place the UI ever learns it — the previous code
        // discarded `data` entirely and copied the local draft as the new
        // `original`, so the generated id only ever showed up after a
        // manual reload. Only these 4 fields are merged (not the whole
        // response) so a UI-only field the backend never echoes back at all
        // (`language`) is not clobbered back to its default on every save.
        const config = {
          ...s.config,
          telemetry_enabled: data.telemetry_enabled,
          telemetry_debug_id: data.telemetry_debug_id,
          telemetry_min_level: data.telemetry_min_level,
          telemetry_available: data.telemetry_available,
        }
        return { config, original: { ...config }, dirty: false }
      })
      useToastStore.getState().addToast('Settings saved', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Save failed'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },

  resetSettings: () =>
    set((s) => ({ config: { ...s.original }, dirty: false })),

  regenerateTelemetryId: async () => {
    set({ saving: true, error: null })
    try {
      const data = await api.put<SettingsConfig>('/api/v1/settings', {
        telemetry_regenerate_id: true,
      })
      // Update only telemetry_debug_id in both config and original — NOT
      // the whole response — so any unsaved edits the user made elsewhere
      // in the draft (config) survive a regenerate. Replacing the whole
      // config/original with the server's response (the previous
      // behavior) silently dropped those unsaved edits.
      set((s) => ({
        config: { ...s.config, telemetry_debug_id: data.telemetry_debug_id },
        original: { ...s.original, telemetry_debug_id: data.telemetry_debug_id },
      }))
      useToastStore.getState().addToast('Debug ID regenerated', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to regenerate debug ID'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },
}))

// ---- Providers Store ----

interface ProvidersStore {
  providers: ProviderConfigItem[]
  original: ProviderConfigItem[]
  // Track which providers have a new (user-typed) API key. Never stored in state — only as a local draft.
  // We keep a dirty flag per provider name.
  dirtyKeys: Record<string, string> // providerName -> new key typed by user (never logged)
  dirty: boolean
  loading: boolean
  saving: boolean
  error: string | null
  fetchProviders: () => Promise<void>
  updateProvider: (name: string, patch: Partial<ProviderConfigItem>) => void
  updateProviderKey: (name: string, newKey: string) => void
  saveProviders: () => Promise<void>
  resetProviders: () => void
}

export const useProvidersStore = create<ProvidersStore>((set, get) => ({
  providers: [],
  original: [],
  dirtyKeys: {},
  dirty: false,
  loading: false,
  saving: false,
  error: null,

  fetchProviders: async () => {
    set({ loading: true, error: null })
    try {
      const data = await api.get<{ providers: ProviderConfigItem[] }>('/api/v1/config/providers')
      const providers = data.providers ?? []
      set({ providers, original: providers.map((p) => ({ ...p })), dirty: false, dirtyKeys: {} })
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to load providers'
      set({ error: msg })
    } finally {
      set({ loading: false })
    }
  },

  updateProvider: (name, patch) =>
    set((s) => {
      const providers = s.providers.map((p) =>
        p.name === name ? { ...p, ...patch } : p
      )
      const dirty =
        JSON.stringify(providers) !== JSON.stringify(s.original) ||
        Object.keys(s.dirtyKeys).length > 0
      return { providers, dirty }
    }),

  updateProviderKey: (name, newKey) =>
    set((s) => {
      const dirtyKeys = { ...s.dirtyKeys, [name]: newKey }
      return { dirtyKeys, dirty: true }
    }),

  saveProviders: async () => {
    set({ saving: true, error: null })
    const { providers, dirtyKeys } = get()
    // Merge dirty keys into the payload — never log them
    const payload = providers.map((p) => ({
      ...p,
      apiKey: dirtyKeys[p.name] !== undefined ? dirtyKeys[p.name] : p.apiKey,
    }))
    try {
      const data = await api.put<{ providers: ProviderConfigItem[] }>(
        '/api/v1/config/providers',
        { providers: payload }
      )
      const updated = data.providers ?? []
      set({ providers: updated, original: updated.map((p) => ({ ...p })), dirty: false, dirtyKeys: {} })
      useToastStore.getState().addToast('Providers saved', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Save failed'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },

  resetProviders: () =>
    set((s) => ({ providers: s.original.map((p) => ({ ...p })), dirtyKeys: {}, dirty: false })),
}))

// ---- Agents Store ----

interface AgentsStore {
  agents: AgentConfigItem[]
  original: AgentConfigItem[]
  dirty: boolean
  loading: boolean
  saving: boolean
  error: string | null
  fetchAgents: () => Promise<void>
  updateAgent: (name: string, patch: Partial<AgentConfigItem>) => void
  saveAgents: () => Promise<void>
  resetAgents: () => void
}

export const useAgentsStore = create<AgentsStore>((set, get) => ({
  agents: [],
  original: [],
  dirty: false,
  loading: false,
  saving: false,
  error: null,

  fetchAgents: async () => {
    set({ loading: true, error: null })
    try {
      const data = await api.get<{ agents: AgentConfigItem[] }>('/api/v1/config/agents')
      const agents = data.agents ?? []
      set({ agents, original: agents.map((a) => ({ ...a })), dirty: false })
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to load agents'
      set({ error: msg })
    } finally {
      set({ loading: false })
    }
  },

  updateAgent: (name, patch) =>
    set((s) => {
      const exists = s.agents.some((a) => a.name === name)
      const agents = exists
        ? s.agents.map((a) => (a.name === name ? { ...a, ...patch } : a))
        : [...s.agents, { name, model: '', maxTokens: 0, reasoningEffort: '', thinkingMode: '', autoCompact: false, autoCompactThreshold: 0, ...patch }]
      return { agents, dirty: JSON.stringify(agents) !== JSON.stringify(s.original) }
    }),

  saveAgents: async () => {
    set({ saving: true, error: null })
    try {
      const data = await api.put<{ agents: AgentConfigItem[] }>(
        '/api/v1/config/agents',
        { agents: get().agents }
      )
      const updated = data.agents ?? []
      set({ agents: updated, original: updated.map((a) => ({ ...a })), dirty: false })
      useToastStore.getState().addToast('Agents saved', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Save failed'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },

  resetAgents: () =>
    set((s) => ({ agents: s.original.map((a) => ({ ...a })), dirty: false })),
}))

// ---- Tools Store ----

const TOOLS_DEFAULTS: ToolsConfig = {
  fetchEnabled: false,
  fetchMaxSizeMB: 10,
  googleSearchEnabled: false,
  googleApiKey: '',
  googleSearchEngineId: '',
  braveSearchEnabled: false,
  braveApiKey: '',
  perplexitySearchEnabled: false,
  perplexityApiKey: '',
  exaSearchEnabled: false,
  exaApiKey: '',
  sourcegraphEnabled: false,
  sourcegraphToken: '',
  context7Enabled: false,
  browserType: 'chrome',
  browserExecutable: '',
  browserEnabled: false,
  browserHeadless: true,
  browserTimeout: 30,
  browserUserDataDir: '',
  browserMaxSessions: 3,
  desktopEnabled: false,
  desktopBackend: 'auto',
  desktopAllowPhysicalInput: true,
  desktopMaxNodes: 500,
  desktopDefaultDepth: 3,
  desktopActionTimeout: 10,
  desktopSnapshotTTL: 60,
  desktopScreenshotScale: 1.0,
  desktopAllowedApps: [],
  desktopDeniedApps: [],
}

// Older Pando versions (and config files predating a list option) return `null`
// for the desktop app lists instead of an array. Spreading that over the
// defaults replaces `[]` with `null` and every consumer that calls `.join()`
// throws, taking the whole Tools settings section down.
const normalizeToolsConfig = (data: Partial<ToolsConfig>): ToolsConfig => {
  const merged = { ...TOOLS_DEFAULTS, ...data }
  return {
    ...merged,
    desktopAllowedApps: Array.isArray(merged.desktopAllowedApps) ? merged.desktopAllowedApps : [],
    desktopDeniedApps: Array.isArray(merged.desktopDeniedApps) ? merged.desktopDeniedApps : [],
  }
}

interface ToolsStore {
  config: ToolsConfig
  original: ToolsConfig
  // Dirty key drafts (user-typed API keys before save)
  dirtyKeys: Partial<Record<keyof ToolsConfig, string>>
  dirty: boolean
  loading: boolean
  saving: boolean
  error: string | null
  fetchTools: () => Promise<void>
  updateField: <K extends keyof ToolsConfig>(key: K, value: ToolsConfig[K]) => void
  updateApiKey: (field: keyof ToolsConfig, value: string) => void
  saveTools: () => Promise<void>
  resetTools: () => void
}

export const useToolsStore = create<ToolsStore>((set, get) => ({
  config: { ...TOOLS_DEFAULTS },
  original: { ...TOOLS_DEFAULTS },
  dirtyKeys: {},
  dirty: false,
  loading: false,
  saving: false,
  error: null,

  fetchTools: async () => {
    set({ loading: true, error: null })
    try {
      const data = await api.get<ToolsConfig>('/api/v1/config/tools')
      const merged = normalizeToolsConfig(data)
      set({ config: merged, original: { ...merged }, dirty: false, dirtyKeys: {} })
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to load tools config'
      set({ error: msg })
    } finally {
      set({ loading: false })
    }
  },

  updateField: (key, value) =>
    set((s) => {
      const config = { ...s.config, [key]: value }
      const dirty =
        JSON.stringify(config) !== JSON.stringify(s.original) ||
        Object.keys(s.dirtyKeys).length > 0
      return { config, dirty }
    }),

  updateApiKey: (field, value) =>
    set((s) => ({
      dirtyKeys: { ...s.dirtyKeys, [field]: value },
      dirty: true,
    })),

  saveTools: async () => {
    set({ saving: true, error: null })
    const { config, dirtyKeys } = get()
    // Merge user-typed API keys into payload
    const payload = { ...config, ...dirtyKeys }
    try {
      const data = await api.put<ToolsConfig>('/api/v1/config/tools', payload)
      const updated = normalizeToolsConfig(data)
      set({ config: updated, original: { ...updated }, dirty: false, dirtyKeys: {} })
      useToastStore.getState().addToast('Tools saved', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Save failed'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },

  resetTools: () =>
    set((s) => ({ config: { ...s.original }, dirtyKeys: {}, dirty: false })),
}))

// ---- Bash Store ----

const BASH_DEFAULTS: BashConfig = {
  bannedCommands: [],
  allowedCommands: [],
}

interface BashStore {
  config: BashConfig
  original: BashConfig
  dirty: boolean
  loading: boolean
  saving: boolean
  error: string | null
  fetchBash: () => Promise<void>
  updateField: <K extends keyof BashConfig>(key: K, value: BashConfig[K]) => void
  saveBash: () => Promise<void>
  resetBash: () => void
}

export const useBashStore = create<BashStore>((set, get) => ({
  config: { ...BASH_DEFAULTS },
  original: { ...BASH_DEFAULTS },
  dirty: false,
  loading: false,
  saving: false,
  error: null,

  fetchBash: async () => {
    set({ loading: true, error: null })
    try {
      const data = await api.get<BashConfig>('/api/v1/config/bash')
      const merged = { ...BASH_DEFAULTS, ...data }
      set({ config: merged, original: { ...merged }, dirty: false })
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to load bash config'
      set({ error: msg })
    } finally {
      set({ loading: false })
    }
  },

  updateField: (key, value) =>
    set((s) => {
      const config = { ...s.config, [key]: value }
      return { config, dirty: JSON.stringify(config) !== JSON.stringify(s.original) }
    }),

  saveBash: async () => {
    set({ saving: true, error: null })
    try {
      const data = await api.put<BashConfig>('/api/v1/config/bash', get().config)
      const updated = { ...BASH_DEFAULTS, ...data }
      set({ config: updated, original: { ...updated }, dirty: false })
      useToastStore.getState().addToast('Bash settings saved', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Save failed'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },

  resetBash: () =>
    set((s) => ({ config: { ...s.original }, dirty: false })),
}))

// ---- Sandbox Store ----

interface SandboxStore {
  /** Editable section (global values, locked fields show the enforced value). */
  config: SandboxConfig
  original: SandboxConfig
  /** Last GET/PUT response: status, capability, resolved policy, locks. */
  info: SandboxConfigResponse | null
  dirty: boolean
  loading: boolean
  saving: boolean
  error: string | null
  fetchSandbox: () => Promise<void>
  updateField: <K extends keyof SandboxConfig>(key: K, value: SandboxConfig[K]) => void
  saveSandbox: () => Promise<void>
  resetSandbox: () => void
  /** Refresh only `info` (status badge), leaving any unsaved edit alone. */
  refreshSandboxStatus: () => Promise<void>
  /** True when an overlay locked the given field path (e.g. "sandbox.mode"). */
  isLocked: (path: string) => boolean
}

export const useSandboxStore = create<SandboxStore>((set, get) => ({
  config: {},
  original: {},
  info: null,
  dirty: false,
  loading: false,
  saving: false,
  error: null,

  fetchSandbox: async () => {
    set({ loading: true, error: null })
    try {
      const data = await api.get<SandboxConfigResponse>('/api/v1/config/sandbox')
      const cfg = { ...(data.config ?? {}) }
      set({ info: data, config: cfg, original: { ...cfg }, dirty: false })
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to load sandbox config'
      set({ error: msg })
    } finally {
      set({ loading: false })
    }
  },

  updateField: (key, value) =>
    set((s) => {
      const config = { ...s.config, [key]: value }
      return { config, dirty: JSON.stringify(config) !== JSON.stringify(s.original) }
    }),

  saveSandbox: async () => {
    set({ saving: true, error: null })
    try {
      const data = await api.put<SandboxConfigResponse>('/api/v1/config/sandbox', get().config)
      const cfg = { ...(data.config ?? {}) }
      set({ info: data, config: cfg, original: { ...cfg }, dirty: false })
      useToastStore.getState().addToast('Sandbox settings saved', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Save failed'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },

  resetSandbox: () =>
    set((s) => ({ config: { ...s.original }, dirty: false })),

  refreshSandboxStatus: async () => {
    try {
      const data = await api.get<SandboxConfigResponse>('/api/v1/config/sandbox')
      set({ info: data })
    } catch {
      // The badge is informational: keep the last known status.
    }
  },

  isLocked: (path) => {
    const locked = get().info?.locked ?? []
    return locked.some((p) => p.toLowerCase() === path.toLowerCase())
  },
}))

// ---- Token Optimization Store ----

const TOKEN_OPT_DEFAULTS: TokenOptimizationConfig = {
  readModeDefault: 'full',
  readDedupDisabled: false,
  readModeLearning: false,
  buildCodeGraph: true,
  relatedFilesHint: false,
  savingsLedgerDisabled: false,
  outputFilterEnabled: true,
  outputFilterPaths: [],
}

interface TokenOptimizationStore {
  config: TokenOptimizationConfig
  original: TokenOptimizationConfig
  dirty: boolean
  loading: boolean
  saving: boolean
  error: string | null
  fetchTokenOptimization: () => Promise<void>
  updateField: <K extends keyof TokenOptimizationConfig>(key: K, value: TokenOptimizationConfig[K]) => void
  saveTokenOptimization: () => Promise<void>
  resetTokenOptimization: () => void
}

export const useTokenOptimizationStore = create<TokenOptimizationStore>((set, get) => ({
  config: { ...TOKEN_OPT_DEFAULTS },
  original: { ...TOKEN_OPT_DEFAULTS },
  dirty: false,
  loading: false,
  saving: false,
  error: null,

  fetchTokenOptimization: async () => {
    set({ loading: true, error: null })
    try {
      const data = await api.get<TokenOptimizationConfig>('/api/v1/config/token-optimization')
      const merged = { ...TOKEN_OPT_DEFAULTS, ...data }
      set({ config: merged, original: { ...merged }, dirty: false })
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to load token optimization config'
      set({ error: msg })
    } finally {
      set({ loading: false })
    }
  },

  updateField: (key, value) =>
    set((s) => {
      const config = { ...s.config, [key]: value }
      return { config, dirty: JSON.stringify(config) !== JSON.stringify(s.original) }
    }),

  saveTokenOptimization: async () => {
    set({ saving: true, error: null })
    try {
      const data = await api.put<TokenOptimizationConfig>('/api/v1/config/token-optimization', get().config)
      const updated = { ...TOKEN_OPT_DEFAULTS, ...data }
      set({ config: updated, original: { ...updated }, dirty: false })
      useToastStore.getState().addToast('Token optimization settings saved', 'success')
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Save failed'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    } finally {
      set({ saving: false })
    }
  },

  resetTokenOptimization: () =>
    set((s) => ({ config: { ...s.original }, dirty: false })),
}))
