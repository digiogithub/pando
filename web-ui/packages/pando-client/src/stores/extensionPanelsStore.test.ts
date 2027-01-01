import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const fetchExtensionPanels = vi.hoisted(() => vi.fn())
vi.mock('../services/extensionUI', () => ({ fetchExtensionPanels }))

const panel = { id: 'x.status', extension: 'x', title: 'Status', slot: 'status-bar', entry: '/ext/x/status.js', order: 1 }

async function freshStore() {
  vi.resetModules()
  return (await import('./extensionPanelsStore')).useExtensionPanelsStore
}

beforeEach(() => {
  vi.useFakeTimers()
  fetchExtensionPanels.mockReset()
})
afterEach(() => {
  vi.clearAllTimers()
  vi.useRealTimers()
})

describe('extension panels store', () => {
  it('a failed fetch is retried until the panels arrive', async () => {
    fetchExtensionPanels.mockRejectedValueOnce(new Error('down')).mockRejectedValueOnce(new Error('down'))
    fetchExtensionPanels.mockResolvedValue([panel])
    const store = await freshStore()

    await store.getState().load()
    expect(store.getState().loaded).toBe(false)
    await vi.advanceTimersByTimeAsync(1000)
    expect(fetchExtensionPanels).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1999)
    expect(fetchExtensionPanels).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(1)
    expect(store.getState()).toMatchObject({ panels: [panel], loaded: true })
  })

  it('load() after a failure tries at once and leaves no retry behind', async () => {
    fetchExtensionPanels.mockRejectedValueOnce(new Error('401')).mockResolvedValue([panel])
    const store = await freshStore()
    await store.getState().load()
    await store.getState().load()
    expect(store.getState().loaded).toBe(true)
    await vi.advanceTimersByTimeAsync(60_000)
    expect(fetchExtensionPanels).toHaveBeenCalledTimes(2)
  })

  it('asks once for calls made together, and never again once loaded', async () => {
    fetchExtensionPanels.mockResolvedValue([])
    const store = await freshStore()
    await Promise.all([store.getState().load(), store.getState().load()])
    await store.getState().load()
    expect(fetchExtensionPanels).toHaveBeenCalledTimes(1)
    expect(store.getState().loaded).toBe(true)
  })
})
