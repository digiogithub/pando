import '@/i18n'
import '@testing-library/jest-dom/vitest'
import { act, fireEvent, render, waitFor } from '@testing-library/react'
import { MemoryRouter, useNavigate } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useProjectTabsStore } from '@pando/client/stores/projectTabsStore'
import { useSettingsStore } from '@pando/client/stores/settingsStore'
import type { ProjectTab } from '@pando/client/types'
import api from '@pando/client/services/api'
import ProjectFrameHost from './ProjectFrameHost'

const FRAME_ORIGIN = 'https://frames.test:41234'
let ticketSeq = 0

function makeTab(projectId: string, name: string, webUrl?: string): ProjectTab {
  ticketSeq += 1
  return {
    projectId,
    name,
    path: `/workspace/${projectId}`,
    state: 'running',
    webUrl: webUrl ?? `${FRAME_ORIGIN}/p/${projectId}/?ticket=t-${ticketSeq}`,
    openedAt: '2026-10-01T20:00:00Z',
    busy: false,
  }
}

function RouteControls() {
  const navigate = useNavigate()
  return (
    <div>
      <button type="button" onClick={() => navigate('/chat')}>Go chat</button>
      <button type="button" onClick={() => navigate('/projects/proj-1/workspace')}>Go project one</button>
      <button type="button" onClick={() => navigate('/projects/proj-2/workspace')}>Go project two</button>
    </div>
  )
}

function renderHost(initialEntry = '/projects/proj-1/workspace') {
  return render(
    <MemoryRouter initialEntries={[initialEntry]}>
      <RouteControls />
      <ProjectFrameHost
        controller={{
          dialogs: null,
          focusTab: vi.fn(),
          focusTabByIndex: vi.fn(),
          cycleTabs: vi.fn(),
          closeProjectTab: vi.fn().mockResolvedValue(undefined),
          closeActiveProjectTab: vi.fn(),
          restartProjectTab: vi.fn().mockResolvedValue(undefined),
          revealProject: vi.fn(),
        }}
        shortcutActions={{
          openQuickMenu: vi.fn(),
          openModelSwitcher: vi.fn(),
          toggleSidebar: vi.fn(),
          toggleAutoApprove: vi.fn(),
        }}
      />
    </MemoryRouter>,
  )
}

describe('ProjectFrameHost', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(null, { status: 204 })))
    useSettingsStore.setState((state) => ({
      config: { ...state.config, language: 'en' },
      original: { ...state.original, language: 'en' },
    }))
    useProjectTabsStore.setState({
      tabs: [makeTab('proj-1', 'Project One'), makeTab('proj-2', 'Project Two')],
      activeTabId: 'proj-1',
      focusRequestId: 0,
      order: ['proj-1', 'proj-2'],
      lastMainRoute: '/',
    })
  })

  it('keeps frames mounted when switching the active workspace route', async () => {
    const { container, getByText } = renderHost()

    await waitFor(() => {
      expect(container.querySelectorAll('iframe.shell-projectframe')).toHaveLength(2)
    })

    const firstFrame = container.querySelector('iframe[title="Project One"]')
    const secondFrame = container.querySelector('iframe[title="Project Two"]')

    expect(firstFrame).not.toHaveAttribute('hidden')
    expect(secondFrame).toHaveAttribute('hidden')

    act(() => {
      useProjectTabsStore.getState().focusTab('proj-2')
    })
    fireEvent.click(getByText('Go project two'))

    await waitFor(() => {
      const first = container.querySelector('iframe[title="Project One"]')
      const second = container.querySelector('iframe[title="Project Two"]')
      expect(first).toBe(firstFrame)
      expect(second).toBe(secondFrame)
      expect(first).toHaveAttribute('hidden')
      expect(second).not.toHaveAttribute('hidden')
    })
  })

  it('removes only the closed frame', async () => {
    const { container } = renderHost()

    await waitFor(() => {
      expect(container.querySelectorAll('iframe.shell-projectframe')).toHaveLength(2)
    })

    const secondFrame = container.querySelector('iframe[title="Project Two"]')

    act(() => {
      useProjectTabsStore.setState((state) => ({
        tabs: state.tabs.filter((tab) => tab.projectId !== 'proj-1'),
        order: ['proj-2'],
      }))
    })

    await waitFor(() => {
      expect(container.querySelectorAll('iframe.shell-projectframe')).toHaveLength(1)
      expect(container.querySelector('iframe[title="Project One"]')).toBeNull()
      expect(container.querySelector('iframe[title="Project Two"]')).toBe(secondFrame)
    })
  })

  it('hides every frame when the route is not a workspace route', async () => {
    const { container, getByText } = renderHost()

    await waitFor(() => {
      expect(container.querySelectorAll('iframe.shell-projectframe')).toHaveLength(2)
    })

    fireEvent.click(getByText('Go chat'))

    await waitFor(() => {
      for (const frame of Array.from(container.querySelectorAll('iframe.shell-projectframe'))) {
        expect(frame).toHaveAttribute('hidden')
      }
    })
  })

  it('loads frames from the frame origin with the ticket URL and marks them ready', async () => {
    const { container } = renderHost()

    await waitFor(() => {
      const first = container.querySelector('iframe[title="Project One"]')
      expect(first?.getAttribute('src')).toMatch(new RegExp(`^${FRAME_ORIGIN}/p/proj-1/\\?ticket=`))
    })
    await waitFor(() => {
      const tab = useProjectTabsStore.getState().tabs.find((entry) => entry.projectId === 'proj-1')
      expect(tab?.frameStatus).toBe('ready')
      expect(tab?.frameOrigin).toBe(FRAME_ORIGIN)
    })
    expect(fetch).toHaveBeenCalledWith(`${FRAME_ORIGIN}/health`, expect.objectContaining({ mode: 'no-cors' }))
  })

  it('asks the parent API for a fresh ticket when the tab has none', async () => {
    const post = vi.spyOn(api, 'post').mockResolvedValue({
      web_url: `${FRAME_ORIGIN}/p/proj-3/?ticket=fresh`,
      frame_origin: FRAME_ORIGIN,
    })
    useProjectTabsStore.setState({
      tabs: [{ ...makeTab('proj-3', 'Project Three'), webUrl: undefined }],
      activeTabId: 'proj-3',
      order: ['proj-3'],
    })
    const { container } = renderHost('/projects/proj-3/workspace')

    await waitFor(() => {
      expect(container.querySelector('iframe[title="Project Three"]')?.getAttribute('src'))
        .toBe(`${FRAME_ORIGIN}/p/proj-3/?ticket=fresh`)
    })
    expect(post).toHaveBeenCalledWith('/api/v1/projects/proj-3/web/ticket', {})
  })

  it('never frames the parent origin and reports the tab unavailable', async () => {
    vi.spyOn(api, 'post').mockResolvedValue({ web_url: `${window.location.origin}/p/proj-4/?ticket=x` })
    useProjectTabsStore.setState({
      tabs: [makeTab('proj-4', 'Project Four', `${window.location.origin}/api/v1/projects/proj-4/web/?ticket=y`)],
      activeTabId: 'proj-4',
      order: ['proj-4'],
    })
    const { container } = renderHost('/projects/proj-4/workspace')

    await waitFor(() => {
      const tab = useProjectTabsStore.getState().tabs.find((entry) => entry.projectId === 'proj-4')
      expect(tab?.frameStatus).toBe('unavailable')
    })
    expect(container.querySelector('iframe[title="Project Four"]')).toBeNull()
  })

  it('reports an unreachable frame origin so the workspace can explain it', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('certificate refused')))
    renderHost()

    await waitFor(() => {
      const tab = useProjectTabsStore.getState().tabs.find((entry) => entry.projectId === 'proj-1')
      expect(tab?.frameStatus).toBe('unreachable')
      expect(tab?.frameOrigin).toBe(FRAME_ORIGIN)
    })
  })
})
