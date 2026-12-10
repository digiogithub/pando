import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import api, { GateClosedError } from '../services/api'
import { OPEN_GATE } from '../services/gate'
import { useGateStore } from './gateStore'

function respond(status: number, body: unknown) {
  return new Response(typeof body === 'string' ? body : JSON.stringify(body), {
    status,
    headers: { 'Content-Type': typeof body === 'string' ? 'text/plain' : 'application/json' },
  })
}

beforeEach(() => useGateStore.setState({ gate: OPEN_GATE }))
afterEach(() => vi.unstubAllGlobals())

// CORE-27: the shell learns the gate from the status route and from a refused
// request, and a refusal is not an error the caller has to render.
describe('gate store', () => {
  it('starts open', () => {
    expect(useGateStore.getState().gate.ready).toBe(true)
  })

  it('refresh reads the status route', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => respond(200, { ready: false, reason: 'signin_required', title: 'Sign in' })))
    await useGateStore.getState().refresh()
    expect(useGateStore.getState().gate).toMatchObject({ ready: false, reason: 'signin_required' })
  })

  it('refresh opens the gate again when the host says it is ready', async () => {
    useGateStore.setState({ gate: { ready: false, reason: 'signin_required' } })
    vi.stubGlobal('fetch', vi.fn(async () => respond(200, { ready: true })))
    await useGateStore.getState().refresh()
    expect(useGateStore.getState().gate.ready).toBe(true)
  })

  it('a request the host refuses because the gate is closed brings the gate up', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => respond(403, { error: 'startup_gate_closed', reason: 'signin_required', title: 'Sign in' })))
    await expect(api.get('/api/v1/sessions')).rejects.toBeInstanceOf(GateClosedError)
    expect(useGateStore.getState().gate).toMatchObject({ ready: false, reason: 'signin_required', title: 'Sign in' })
  })

  it('any other 403 stays an ordinary error and leaves the gate alone', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => respond(403, { error: 'cross_origin_forbidden' })))
    await expect(api.get('/api/v1/sessions')).rejects.not.toBeInstanceOf(GateClosedError)
    expect(useGateStore.getState().gate.ready).toBe(true)
  })

  it('a 401 is still an expired token, not the gate', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => respond(401, '{"error":"unauthorized"}')))
    await expect(api.get('/api/v1/sessions')).rejects.toThrow('Unauthorized')
    expect(useGateStore.getState().gate.ready).toBe(true)
  })
})
