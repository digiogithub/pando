import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import api from '../services/api'
import type { SkillProposal } from '../types'
import { proposalErrorMessage, startProposalCountPolling, useSkillProposalsStore } from './skillProposalsStore'

const proposal = (id: string, status = 'pending'): SkillProposal => ({
  id,
  kind: 'patch',
  skill: 'go-testing',
  skill_path: '/skills/go-testing/SKILL.md',
  status,
  origin: 'judge',
  confidence: 0.8,
  created: '2026-12-26T10:00:00Z',
  rationale: 'tighten the test command',
  diff: '--- a\n+++ b\n@@ -1 +1 @@\n-old\n+new\n',
  path: `/proposals/${id}.json`,
})

describe('skillProposalsStore', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    useSkillProposalsStore.setState({
      proposals: [], filter: 'pending', pending: 0, newCount: 0, loading: false, error: null, busyId: null,
    })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('loads proposals filtered by status', async () => {
    const get = vi.spyOn(api, 'get').mockResolvedValue({ proposals: [proposal('p1')], pending: 3 } as never)
    await useSkillProposalsStore.getState().fetchProposals('pending')
    expect(get).toHaveBeenCalledWith('/api/v1/skills/proposals?status=pending')
    const s = useSkillProposalsStore.getState()
    expect(s.proposals.map((p) => p.id)).toEqual(['p1'])
    expect(s.pending).toBe(3)
    expect(s.loading).toBe(false)
  })

  it('sends no status for the "all" filter and keeps the filter', async () => {
    const get = vi.spyOn(api, 'get').mockResolvedValue({ proposals: null, pending: 0 } as never)
    await useSkillProposalsStore.getState().fetchProposals('all')
    expect(get).toHaveBeenCalledWith('/api/v1/skills/proposals')
    expect(useSkillProposalsStore.getState().filter).toBe('all')
    expect(useSkillProposalsStore.getState().proposals).toEqual([])
  })

  it('surfaces a list error with the server message', async () => {
    vi.spyOn(api, 'get').mockRejectedValue(new Error('{"error":"skills dir missing"}'))
    await useSkillProposalsStore.getState().fetchProposals()
    expect(useSkillProposalsStore.getState().error).toBe('skills dir missing')
  })

  it('reads the pending and new counts, and stays quiet when the endpoint fails', async () => {
    const get = vi.spyOn(api, 'get').mockResolvedValueOnce({ pending: 4, new: 2 } as never)
    await useSkillProposalsStore.getState().fetchCount()
    expect(get).toHaveBeenCalledWith('/api/v1/skills/proposals/count')
    expect(useSkillProposalsStore.getState()).toMatchObject({ pending: 4, newCount: 2 })

    get.mockRejectedValueOnce(new Error('HTTP 404'))
    await useSkillProposalsStore.getState().fetchCount()
    expect(useSkillProposalsStore.getState()).toMatchObject({ pending: 4, newCount: 2 })
  })

  it('markSeen resets the new count and acknowledges on the server', async () => {
    useSkillProposalsStore.setState({ newCount: 2 })
    const post = vi.spyOn(api, 'post').mockResolvedValue({ ok: true } as never)
    await useSkillProposalsStore.getState().markSeen()
    expect(post).toHaveBeenCalledWith('/api/v1/skills/proposals/seen', {})
    expect(useSkillProposalsStore.getState().newCount).toBe(0)
  })

  it('applies a proposal and reloads list and count', async () => {
    useSkillProposalsStore.setState({ proposals: [proposal('p1')] })
    const post = vi.spyOn(api, 'post').mockResolvedValue({ proposal: proposal('p1', 'applied'), ledger_id: 'l1' } as never)
    const get = vi.spyOn(api, 'get').mockImplementation((path: string) =>
      Promise.resolve((path.endsWith('/count') ? { pending: 0, new: 0 } : { proposals: [], pending: 0 }) as never),
    )
    const res = await useSkillProposalsStore.getState().apply('p1')
    expect(post).toHaveBeenCalledWith('/api/v1/skills/proposals/p1/apply', {})
    expect(res.ledger_id).toBe('l1')
    expect(get).toHaveBeenCalledWith('/api/v1/skills/proposals?status=pending')
    expect(get).toHaveBeenCalledWith('/api/v1/skills/proposals/count')
    expect(useSkillProposalsStore.getState().busyId).toBeNull()
  })

  it('throws the server message when apply is refused (stale) and still reloads', async () => {
    vi.spyOn(api, 'post').mockRejectedValue(new Error('{"error":"proposal is stale: skill changed"}'))
    const get = vi.spyOn(api, 'get').mockResolvedValue({ proposals: [proposal('p1', 'stale')], pending: 0 } as never)
    await expect(useSkillProposalsStore.getState().apply('p1')).rejects.toThrow('proposal is stale: skill changed')
    expect(get).toHaveBeenCalled()
    expect(useSkillProposalsStore.getState().busyId).toBeNull()
  })

  it('rejects a proposal', async () => {
    const post = vi.spyOn(api, 'post').mockResolvedValue({ proposal: proposal('p 2', 'rejected') } as never)
    vi.spyOn(api, 'get').mockResolvedValue({ proposals: [], pending: 0 } as never)
    const p = await useSkillProposalsStore.getState().reject('p 2')
    expect(post).toHaveBeenCalledWith('/api/v1/skills/proposals/p%202/reject', {})
    expect(p.status).toBe('rejected')
  })

  it('runs a single shared count poller', async () => {
    vi.useFakeTimers()
    const get = vi.spyOn(api, 'get').mockResolvedValue({ pending: 1, new: 0 } as never)
    const stopA = startProposalCountPolling(1000)
    const stopB = startProposalCountPolling(1000)
    expect(get).toHaveBeenCalledTimes(1)
    vi.advanceTimersByTime(1000)
    expect(get).toHaveBeenCalledTimes(2)
    stopA()
    vi.advanceTimersByTime(1000)
    expect(get).toHaveBeenCalledTimes(3)
    stopB()
    vi.advanceTimersByTime(5000)
    expect(get).toHaveBeenCalledTimes(3)
  })

  it('extracts error messages from JSON and plain bodies', () => {
    expect(proposalErrorMessage(new Error('{"error":"nope"}'))).toBe('nope')
    expect(proposalErrorMessage(new Error('HTTP 500'))).toBe('HTTP 500')
  })
})
