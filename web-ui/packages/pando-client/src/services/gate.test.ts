import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('./api', () => ({ default: { get: vi.fn(), post: vi.fn() } }))

import api from './api'
import { fetchGateStatus, OPEN_GATE, parseGateRefusal, runGateAction, safeHref } from './gate'

afterEach(() => vi.clearAllMocks())

// CORE-27: a refusal while an extension keeps the host closed carries the gate
// state; any other 403 is not one.
describe('parseGateRefusal', () => {
  it('reads the gate state out of the host refusal', () => {
    const state = parseGateRefusal(JSON.stringify({
      error: 'startup_gate_closed', ready: false, reason: 'signin_required', title: 'Sign in',
      message: 'Sign in to continue.', action: { label: 'Sign in', route: '/api/ext/control/login' },
    }))
    expect(state).toMatchObject({ ready: false, reason: 'signin_required', title: 'Sign in' })
    expect(state?.action?.route).toBe('/api/ext/control/login')
  })

  it('ignores a 403 that is not the gate', () => {
    expect(parseGateRefusal(JSON.stringify({ error: 'cross_origin_forbidden' }))).toBeNull()
    expect(parseGateRefusal('forbidden')).toBeNull()
    expect(parseGateRefusal('')).toBeNull()
  })

  it('always reports a refusal as not ready, whatever the body says', () => {
    expect(parseGateRefusal(JSON.stringify({ error: 'startup_gate_closed', ready: true }))?.ready).toBe(false)
  })
})

describe('fetchGateStatus', () => {
  it('returns what the host reports', async () => {
    vi.mocked(api.get).mockResolvedValue({ ready: false, reason: 'signin_required' })
    expect(await fetchGateStatus()).toMatchObject({ ready: false, reason: 'signin_required' })
  })

  it('is open when the host has no gate route or cannot be asked', async () => {
    vi.mocked(api.get).mockRejectedValue(new Error('HTTP 404'))
    expect(await fetchGateStatus()).toEqual(OPEN_GATE)
    vi.mocked(api.get).mockResolvedValue('<html>')
    expect(await fetchGateStatus()).toEqual(OPEN_GATE)
  })
})

describe('runGateAction', () => {
  it('posts to an extension route', async () => {
    await runGateAction({ label: 'Sign in', route: '/api/ext/control/login' })
    expect(api.post).toHaveBeenCalledWith('/api/ext/control/login', {})
  })

  it('refuses a route outside the extension routes', async () => {
    await expect(runGateAction({ label: 'x', route: '/api/v1/sessions' })).rejects.toThrow()
    expect(api.post).not.toHaveBeenCalled()
  })
})

describe('safeHref', () => {
  it('keeps http and https links', () => {
    expect(safeHref('https://control.example/device?user_code=ABCD')).toBe('https://control.example/device?user_code=ABCD')
    expect(safeHref('http://localhost:8080/x')).toBe('http://localhost:8080/x')
  })

  it('drops anything that could run code or is not a link', () => {
    expect(safeHref('javascript:alert(1)')).toBeNull()
    expect(safeHref('data:text/html,<script>1</script>')).toBeNull()
    expect(safeHref('not a url')).toBeNull()
    expect(safeHref(undefined)).toBeNull()
    expect(safeHref('')).toBeNull()
  })
})
