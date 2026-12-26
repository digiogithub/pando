import { create } from 'zustand'
import type {
  SkillProposal,
  SkillProposalApplyResult,
  SkillProposalCount,
  SkillProposalStatus,
} from '../types'
import api from '../services/api'

/** Status filter of the proposals list; 'all' sends no status. */
export type SkillProposalFilter = SkillProposalStatus | 'all'

const BASE = '/api/v1/skills/proposals'

/** How often the pending count is refreshed while something displays it. */
export const PROPOSAL_COUNT_POLL_MS = 60_000

/**
 * Extracts the server message of an api error: `fetchApi` throws
 * Error(bodyText) and the server answers `{"error": "..."}`.
 */
export function proposalErrorMessage(err: unknown): string {
  const raw = err instanceof Error ? err.message : String(err)
  try {
    const parsed = JSON.parse(raw) as { error?: string }
    if (parsed && typeof parsed.error === 'string' && parsed.error) return parsed.error
  } catch {
    // not JSON
  }
  return raw || 'unknown error'
}

interface SkillProposalsStore {
  proposals: SkillProposal[]
  filter: SkillProposalFilter
  /** Pending proposals (all of them, not only those in the list). */
  pending: number
  /** Pending proposals created since the user last acknowledged them. */
  newCount: number
  loading: boolean
  /** Error of the last list load. */
  error: string | null
  /** Proposal being applied or rejected. */
  busyId: string | null
  fetchProposals: (filter?: SkillProposalFilter) => Promise<void>
  fetchCount: () => Promise<void>
  /** Acknowledges the pending proposals: resets the "new" count. */
  markSeen: () => Promise<void>
  /** Applies a proposal. Throws an Error carrying the server message (e.g. stale). */
  apply: (id: string) => Promise<SkillProposalApplyResult>
  /** Rejects a proposal. Throws an Error carrying the server message. */
  reject: (id: string) => Promise<SkillProposal>
}

// Guards against a slow list response overwriting a newer one.
let listSeq = 0

export const useSkillProposalsStore = create<SkillProposalsStore>((set, get) => {
  const decide = async <T extends { proposal: SkillProposal }>(id: string, action: 'apply' | 'reject'): Promise<T> => {
    set({ busyId: id })
    let res: T | undefined
    let failure: unknown = null
    try {
      res = await api.post<T>(`${BASE}/${encodeURIComponent(id)}/${action}`, {})
      // Show the new state right away; the list reload below drops it when
      // the filter no longer matches.
      const updated = res?.proposal
      if (updated) set((s) => ({ proposals: s.proposals.map((p) => (p.id === id ? updated : p)) }))
    } catch (err) {
      failure = err
    }
    set({ busyId: null })
    // A refused apply (stale) also changes the proposal state: reload both.
    await Promise.all([get().fetchProposals(), get().fetchCount()])
    // Rethrow with the readable server message (e.g. "proposal is stale").
    if (failure) throw new Error(proposalErrorMessage(failure))
    return res as T
  }

  return {
    proposals: [],
    filter: 'pending',
    pending: 0,
    newCount: 0,
    loading: false,
    error: null,
    busyId: null,

    fetchProposals: async (filter) => {
      const f = filter ?? get().filter
      const seq = ++listSeq
      set({ filter: f, loading: true, error: null })
      try {
        const query = f === 'all' ? '' : `?status=${encodeURIComponent(f)}`
        const data = await api.get<{ proposals: SkillProposal[] | null; pending?: number }>(`${BASE}${query}`)
        if (seq !== listSeq) return
        set({
          proposals: data?.proposals ?? [],
          ...(typeof data?.pending === 'number' ? { pending: data.pending } : {}),
        })
      } catch (err) {
        if (seq !== listSeq) return
        set({ proposals: [], error: proposalErrorMessage(err) })
      } finally {
        if (seq === listSeq) set({ loading: false })
      }
    },

    fetchCount: async () => {
      try {
        const data = await api.get<SkillProposalCount>(`${BASE}/count`)
        set({ pending: data?.pending ?? 0, newCount: data?.new ?? 0 })
      } catch {
        // An older server without the endpoint, or a transient failure: keep
        // the badge quiet rather than surfacing an error.
      }
    },

    markSeen: async () => {
      // Always acknowledge on the server: the local count may be stale.
      set({ newCount: 0 })
      try {
        await api.post(`${BASE}/seen`, {})
      } catch {
        // Best effort: the hint reappears on the next count if this failed.
      }
    },

    apply: (id) => decide<SkillProposalApplyResult>(id, 'apply'),
    reject: (id) => decide<{ proposal: SkillProposal }>(id, 'reject').then((r) => r.proposal),
  }
})

// Shared poller: several components (sidebar variants, hint) can ask for the
// count, but only one timer runs.
let pollers = 0
let pollTimer: ReturnType<typeof setInterval> | null = null

/** Starts polling the pending count; returns the function that stops it. */
export function startProposalCountPolling(intervalMs = PROPOSAL_COUNT_POLL_MS): () => void {
  pollers++
  if (pollers === 1) {
    void useSkillProposalsStore.getState().fetchCount()
    pollTimer = setInterval(() => {
      void useSkillProposalsStore.getState().fetchCount()
    }, intervalMs)
  }
  let stopped = false
  return () => {
    if (stopped) return
    stopped = true
    pollers--
    if (pollers === 0 && pollTimer) {
      clearInterval(pollTimer)
      pollTimer = null
    }
  }
}
