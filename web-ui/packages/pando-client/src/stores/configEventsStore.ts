import { create } from 'zustand'
import api, { getBaseURL } from '../services/api'
import { useSettingsStore, useAgentsStore, useProvidersStore } from './settingsStore'

export interface ConfigChangeEvent {
  section: string
  timestamp: string
  source: 'tui' | 'webui' | 'file' | 'overlay'
  /** A more specific kind of change, e.g. 'overlay_applied' or 'restart_required'. */
  event?: string
  changedKeys?: string[]
}

interface ConfigEventsStore {
  connected: boolean
  /** A setting read only at start-up changed; it applies after a restart (CORE-21). */
  restartRequired: boolean
  setRestartRequired: (required: boolean) => void
  _es: EventSource | null
  connect: () => void
  disconnect: () => void
}

let _backoffMs = 1_000
const MAX_BACKOFF_MS = 30_000

export const useConfigEventsStore = create<ConfigEventsStore>((set, get) => ({
  connected: false,
  restartRequired: false,
  setRestartRequired: (required) => set({ restartRequired: required }),
  _es: null,

  connect: () => {
    // Avoid duplicate connections
    if (get()._es) return

    const open = () => {
      // EventSource cannot send custom headers, so we pass the auth token as a
      // query parameter (the server auth middleware accepts ?token=...).
      const token = api.getToken()
      const base = getBaseURL()
      const url = token
        ? `${base}/api/v1/config/events?token=${encodeURIComponent(token)}`
        : `${base}/api/v1/config/events`
      const es = new EventSource(url)

      es.onopen = () => {
        _backoffMs = 1_000
        set({ connected: true, _es: es })
      }

      es.onmessage = (evt) => {
        try {
          const event: ConfigChangeEvent = JSON.parse(evt.data)
          if (event.event === 'restart_required') {
            set({ restartRequired: true })
            return
          }
          // Skip events originating from the Web-UI itself to avoid loops.
          if (event.source === 'webui') return
          // Re-fetch settings so the form reflects the new values.
          useSettingsStore.getState().fetchSettings()
          // Agents and providers live in their own stores. Selecting the coder
          // model fills in every agent that had none (summarizer, title, task,
          // …), so those must be refreshed too — including for a change the
          // Web-UI itself triggered, which the backend reports with a source
          // other than "webui" precisely so it is not filtered out above.
          if (!event.section || event.section === 'agents') {
            useAgentsStore.getState().fetchAgents()
          }
          if (!event.section || event.section === 'providers' || event.section === 'provider_accounts') {
            useProvidersStore.getState().fetchProviders()
          }
        } catch {
          // Ignore malformed events
        }
      }

      es.onerror = () => {
        es.close()
        set({ connected: false, _es: null })
        // Exponential back-off reconnect
        setTimeout(() => {
          _backoffMs = Math.min(_backoffMs * 2, MAX_BACKOFF_MS)
          open()
        }, _backoffMs)
      }
    }

    open()
  },

  disconnect: () => {
    const { _es } = get()
    if (_es) {
      _es.close()
      set({ connected: false, _es: null })
    }
  },
}))

/**
 * useConfigEvents starts the SSE connection when the component mounts and
 * stops it when it unmounts.
 *
 * Usage:
 *   useConfigEvents()
 */
export function useConfigEvents() {
  const { connect, disconnect } = useConfigEventsStore()
  // Using a ref pattern via useEffect requires React — we import it here.
  // This hook is intentionally lightweight: call connect/disconnect from
  // the component's own useEffect.
  return { connect, disconnect }
}
