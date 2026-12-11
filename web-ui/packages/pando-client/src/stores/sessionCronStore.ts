import { create } from 'zustand'
import api from '../services/api'
import type { SessionCron } from '../types'
import { useToastStore } from './toastStore'

interface SessionCronStore {
  /** Jobs of the session `sessionId`; the list only ever holds one session. */
  sessionId: string | null
  crons: SessionCron[]
  error: string | null
  fetchCrons: (sessionId: string) => Promise<void>
  cancelCron: (sessionId: string, cronId: string) => Promise<void>
  clear: () => void
}

// Token of the latest fetch: a response that is no longer the latest request
// (the user switched sessions meanwhile) must not overwrite the current list.
let latestFetch = 0

export const useSessionCronStore = create<SessionCronStore>((set, get) => ({
  sessionId: null,
  crons: [],
  error: null,

  fetchCrons: async (sessionId) => {
    const token = ++latestFetch
    try {
      const data = await api.get<{ crons: SessionCron[] }>(`/api/v1/sessions/${sessionId}/crons`)
      if (token !== latestFetch) return
      set({ sessionId, crons: data.crons ?? [], error: null })
    } catch (e) {
      if (token !== latestFetch) return
      set({ sessionId, crons: [], error: e instanceof Error ? e.message : 'Failed to load scheduled jobs' })
    }
  },

  cancelCron: async (sessionId, cronId) => {
    try {
      await api.delete(`/api/v1/sessions/${sessionId}/crons/${cronId}`)
      // Only touch the list when it still shows the session the job belongs to.
      if (get().sessionId === sessionId) {
        set((s) => ({ crons: s.crons.filter((c) => c.id !== cronId), error: null }))
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Failed to cancel the scheduled job'
      set({ error: msg })
      useToastStore.getState().addToast(msg, 'error')
    }
  },

  clear: () => {
    latestFetch++
    set({ sessionId: null, crons: [], error: null })
  },
}))
