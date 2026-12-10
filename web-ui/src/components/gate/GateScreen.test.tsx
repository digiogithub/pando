import '@testing-library/jest-dom/vitest'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import GateScreen from './GateScreen'
import { useGateStore } from '@pando/client/stores/gateStore'
import { OPEN_GATE, type GateState } from '@pando/client/services/gate'

vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string, fallback?: string) => fallback ?? key }),
}))

function setGate(gate: GateState, refresh = vi.fn(async () => {})) {
  useGateStore.setState({ gate, refresh })
  return refresh
}

function respond(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

beforeEach(() => useGateStore.setState({ gate: OPEN_GATE }))
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
  vi.useRealTimers()
})

// CORE-27: while the host is closed the shell shows what the extension says,
// the link and the button it offers, and nothing else.
describe('GateScreen', () => {
  it('shows the extension title and message', () => {
    setGate({ ready: false, reason: 'signin_required', title: 'Sign in', message: 'Sign in to continue.' })
    render(<GateScreen />)
    expect(screen.getByRole('heading', { name: 'Sign in' })).toBeInTheDocument()
    expect(screen.getByText('Sign in to continue.')).toBeInTheDocument()
  })

  it('falls back to a neutral title when the extension gave none', () => {
    setGate({ ready: false, reason: 'closed' })
    render(<GateScreen />)
    expect(screen.getByRole('heading', { name: 'Not available yet' })).toBeInTheDocument()
  })

  it('opens the link in a new tab without leaking the opener', () => {
    setGate({ ready: false, reason: 'signin_required', link: 'https://control.example/device?user_code=ABCD' })
    render(<GateScreen />)
    const link = screen.getByRole('link', { name: 'Open the page' })
    expect(link).toHaveAttribute('href', 'https://control.example/device?user_code=ABCD')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link.getAttribute('rel')).toContain('noopener')
  })

  it('never renders a link that could run code', () => {
    setGate({ ready: false, reason: 'signin_required', link: 'javascript:alert(1)' })
    render(<GateScreen />)
    expect(screen.queryByRole('link')).toBeNull()
  })

  it('starts the step with the action button and asks the gate again', async () => {
    const refresh = setGate({
      ready: false, reason: 'signin_required',
      action: { label: 'Sign in', route: '/api/ext/control/login' },
    })
    const fetchMock = vi.fn(async () => respond(200, { state: 'pending' }))
    vi.stubGlobal('fetch', fetchMock)
    render(<GateScreen />)

    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    await waitFor(() => expect(refresh).toHaveBeenCalled())
    const [url, init] = fetchMock.mock.calls[0] as unknown as [string, RequestInit]
    expect(url).toContain('/api/ext/control/login')
    expect(init.method).toBe('POST')
  })

  it('says so when the step could not be started', async () => {
    setGate({ ready: false, reason: 'signin_required', action: { label: 'Sign in', route: '/api/ext/control/login' } })
    vi.stubGlobal('fetch', vi.fn(async () => respond(502, { error: 'Control unreachable' })))
    render(<GateScreen />)

    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))

    expect(await screen.findByText('That could not be started. Try again.')).toBeInTheDocument()
  })

  it('polls the gate so the app takes over by itself when it opens', () => {
    vi.useFakeTimers()
    const refresh = setGate({ ready: false, reason: 'signin_required' })
    render(<GateScreen />)
    expect(refresh).not.toHaveBeenCalled()
    vi.advanceTimersByTime(2100)
    expect(refresh).toHaveBeenCalled()
  })
})
