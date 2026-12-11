import { beforeEach, describe, expect, it, vi } from 'vitest'
import api from '../services/api'
import { useSessionCronStore } from './sessionCronStore'

const job = (id: string) => ({
  id, schedule: 'every 5 minutes', prompt: 'check', recurring: true,
  created_at: '2026-12-11T10:00:00Z', next_fire: '2026-12-11T10:05:00Z',
})

describe('sessionCronStore', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    useSessionCronStore.getState().clear()
  })

  it('loads the jobs of a session', async () => {
    const get = vi.spyOn(api, 'get').mockResolvedValue({ crons: [job('a1')] } as never)
    await useSessionCronStore.getState().fetchCrons('s1')
    expect(get).toHaveBeenCalledWith('/api/v1/sessions/s1/crons')
    expect(useSessionCronStore.getState().crons.map((c) => c.id)).toEqual(['a1'])
  })

  it('cancels a job and removes it locally', async () => {
    useSessionCronStore.setState({ sessionId: 's1', crons: [job('a1'), job('b2')] })
    const del = vi.spyOn(api, 'delete').mockResolvedValue({} as never)
    await useSessionCronStore.getState().cancelCron('s1', 'a1')
    expect(del).toHaveBeenCalledWith('/api/v1/sessions/s1/crons/a1')
    expect(useSessionCronStore.getState().crons.map((c) => c.id)).toEqual(['b2'])
  })

  it('shows an empty list when the request fails', async () => {
    vi.spyOn(api, 'get').mockRejectedValue(new Error('boom'))
    await useSessionCronStore.getState().fetchCrons('s1')
    expect(useSessionCronStore.getState().crons).toEqual([])
  })

  it('ignores a stale response for a session that is no longer requested', async () => {
    let resolveSlow: (v: unknown) => void = () => {}
    const get = vi.spyOn(api, 'get')
    get.mockImplementationOnce(() => new Promise((r) => { resolveSlow = r }) as never)
    get.mockResolvedValueOnce({ crons: [job('fresh')] } as never)
    const slow = useSessionCronStore.getState().fetchCrons('s1')
    await useSessionCronStore.getState().fetchCrons('s2')
    resolveSlow({ crons: [job('stale')] })
    await slow
    expect(useSessionCronStore.getState().sessionId).toBe('s2')
    expect(useSessionCronStore.getState().crons.map((c) => c.id)).toEqual(['fresh'])
  })

  it('surfaces a cancel failure instead of throwing and keeps the job', async () => {
    useSessionCronStore.setState({ sessionId: 's1', crons: [job('a1')] })
    vi.spyOn(api, 'delete').mockRejectedValue(new Error('nope'))
    await expect(useSessionCronStore.getState().cancelCron('s1', 'a1')).resolves.toBeUndefined()
    expect(useSessionCronStore.getState().error).toBe('nope')
    expect(useSessionCronStore.getState().crons.map((c) => c.id)).toEqual(['a1'])
  })
})
