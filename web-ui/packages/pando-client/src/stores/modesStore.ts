import { create } from 'zustand'
import api from '../services/api'

/** One operating mode as the picker shows it: a plain name and a sentence, never a model. */
export interface ModeItem {
  id: string
  label: string
  description: string
}

interface ModesResponse {
  available: boolean
  modes: ModeItem[]
  default: string
  userDefault: string
  selected: string
}

interface ModesState {
  /** True once the first load finished, so surfaces do not flash the model picker. */
  loaded: boolean
  /** True when an extension offers modes: the mode picker replaces the model picker. */
  available: boolean
  modes: ModeItem[]
  /** Mode in force for the session the state was loaded for. */
  selected: string
  /** The user's own default for new sessions ("" when unset). */
  userDefault: string
  load: (sessionId?: string | null) => Promise<void>
  /** Picks a mode: for the session when there is one, otherwise as the user's default. */
  select: (id: string, sessionId?: string | null) => Promise<void>
}

function apply(res: ModesResponse) {
  return {
    loaded: true,
    available: !!res.available && (res.modes?.length ?? 0) > 0,
    modes: res.modes ?? [],
    selected: res.selected ?? '',
    userDefault: res.userDefault ?? '',
  }
}

/**
 * Operating modes the loaded extension offers in place of a model choice. A
 * plain Pando has none, `available` stays false and the model picker is used.
 */
export const useModesStore = create<ModesState>((set) => ({
  loaded: false,
  available: false,
  modes: [],
  selected: '',
  userDefault: '',

  load: async (sessionId) => {
    try {
      const q = sessionId ? `?sessionId=${encodeURIComponent(sessionId)}` : ''
      set(apply(await api.get<ModesResponse>(`/api/v1/modes${q}`)))
    } catch {
      // An older backend has no modes endpoint: behave like a plain Pando.
      set({ loaded: true, available: false, modes: [], selected: '' })
    }
  },

  select: async (id, sessionId) => {
    const res = sessionId
      ? await api.put<ModesResponse>('/api/v1/modes/active', { sessionId, mode: id })
      : await api.put<ModesResponse>('/api/v1/modes/default', { mode: id })
    set(apply(res))
  },
}))
