import '@testing-library/jest-dom/vitest'
import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import Sidebar from './Sidebar'
import HiddenRouteGuard from './HiddenRouteGuard'
import { useServerStore } from '@pando/client/stores/serverStore'
import { useSessionStore } from '@pando/client/stores/sessionStore'
import { useUIPolicyStore } from '@pando/client/stores/uiPolicyStore'
import { EMPTY_UI_POLICY } from '@pando/client/services/uiPolicy'

vi.mock('react-i18next', () => ({
  useTranslation: () => ({ t: (key: string, fallback?: string) => fallback ?? key }),
}))

// The guard loads the policy on mount; the tests set it directly instead.
function setHiddenRoutes(hiddenRoutes: string[]) {
  useUIPolicyStore.setState({
    policy: { ...EMPTY_UI_POLICY, hiddenRoutes },
    loaded: true,
    load: async () => {},
  })
}

describe('UI policy hidden routes (CORE-14)', () => {
  it('drops hidden pages from the sidebar', () => {
    useServerStore.setState({ startupMode: '', projectName: '', projectId: '' })
    useSessionStore.setState({
      sessions: [], activeSessionId: null, loading: false,
      sessionsHasMore: false, sessionsLoadingMore: false, sessionsTotal: 0,
    })
    setHiddenRoutes(['orchestrator', 'logs', 'instances'])

    render(
      <MemoryRouter>
        <Sidebar />
      </MemoryRouter>,
    )

    expect(screen.queryByText('nav.orchestrator')).not.toBeInTheDocument()
    expect(screen.queryByText('nav.logs')).not.toBeInTheDocument()
    expect(screen.queryByText('nav.instances')).not.toBeInTheDocument()
    expect(screen.getAllByText('nav.projects').length).toBeGreaterThan(0)
  })

  it('sends a direct visit to a hidden page back to the chat', () => {
    setHiddenRoutes(['logs'])
    render(
      <MemoryRouter initialEntries={['/logs']}>
        <Routes>
          <Route path="/" element={<HiddenRouteGuard><p>chat page</p></HiddenRouteGuard>} />
          <Route path="/logs" element={<HiddenRouteGuard><p>logs page</p></HiddenRouteGuard>} />
        </Routes>
      </MemoryRouter>,
    )
    expect(screen.queryByText('logs page')).not.toBeInTheDocument()
    expect(screen.getByText('chat page')).toBeInTheDocument()
  })

  it('shows a page that is not hidden', () => {
    setHiddenRoutes(['logs'])
    render(
      <MemoryRouter initialEntries={['/orchestrator']}>
        <Routes>
          <Route path="/orchestrator" element={<HiddenRouteGuard><p>orchestrator page</p></HiddenRouteGuard>} />
        </Routes>
      </MemoryRouter>,
    )
    expect(screen.getByText('orchestrator page')).toBeInTheDocument()
  })
})
