import { create } from 'zustand'
import { fetchExtensionPanels, type ExtensionPanel, type ExtensionSlotName } from '../services/extensionUI'

interface ExtensionPanelsState {
  panels: ExtensionPanel[]
  loaded: boolean
  load: () => Promise<void>
  bySlot: (slot: ExtensionSlotName) => ExtensionPanel[]
}

const RETRY_BASE_MS = 1000
const RETRY_MAX_MS = 30_000

let inFlight: Promise<void> | null = null
let retryTimer: ReturnType<typeof setTimeout> | undefined
let failures = 0

/**
 * Holds the extension UI manifest.
 *
 * The manifest is fixed for the life of the binary, so it is fetched once. A
 * failure never stops the shell from rendering, since panels are additive, but
 * it is not an answer either: the host may be restarting or still waiting for a
 * token, so the fetch is retried with a growing delay until it succeeds.
 * Calling load() again tries at once instead of waiting for that delay.
 */
export const useExtensionPanelsStore = create<ExtensionPanelsState>((set, get) => ({
  panels: [],
  loaded: false,

  load: () => {
    if (get().loaded) return Promise.resolve()
    if (inFlight) return inFlight
    clearTimeout(retryTimer)
    inFlight = fetchExtensionPanels()
      .then((panels) => {
        failures = 0
        set({ panels, loaded: true })
      })
      .catch(() => {
        const delay = Math.min(RETRY_BASE_MS * 2 ** failures, RETRY_MAX_MS)
        failures += 1
        retryTimer = setTimeout(() => void get().load(), delay)
      })
      .finally(() => {
        inFlight = null
      })
    return inFlight
  },

  bySlot: (slot) => get().panels.filter((p) => p.slot === slot),
}))
