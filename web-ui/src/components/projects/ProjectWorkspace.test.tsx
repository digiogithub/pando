import '@/i18n'
import '@testing-library/jest-dom/vitest'
import { fireEvent, render } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useProjectTabsStore } from '@pando/client/stores/projectTabsStore'
import type { ProjectTab } from '@pando/client/types'
import ProjectWorkspace from './ProjectWorkspace'

const FRAME_ORIGIN = 'https://127.0.0.1:41234'

function setTab(overrides: Partial<ProjectTab>) {
  useProjectTabsStore.setState({
    tabs: [{
      projectId: 'proj-1',
      name: 'Project One',
      path: '/workspace/proj-1',
      state: 'running',
      openedAt: '2026-10-01T20:00:00Z',
      ...overrides,
    }],
    activeTabId: 'proj-1',
    order: ['proj-1'],
  })
}

function renderWorkspace() {
  return render(
    <MemoryRouter initialEntries={['/projects/proj-1/workspace']}>
      <Routes>
        <Route path="/projects/:id/workspace" element={<ProjectWorkspace />} />
      </Routes>
    </MemoryRouter>,
  )
}

describe('ProjectWorkspace frame status', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
  })

  it('stays transparent over a ready frame', () => {
    setTab({ frameStatus: 'ready', frameOrigin: FRAME_ORIGIN })
    const { container } = renderWorkspace()
    expect(container.querySelector('[data-state="running"]')).toBeInTheDocument()
  })

  it('explains an unreachable frame origin and offers to open it and retry', () => {
    const open = vi.spyOn(window, 'open').mockReturnValue(null)
    setTab({ frameStatus: 'unreachable', frameOrigin: FRAME_ORIGIN })
    const { container, getByText } = renderWorkspace()

    expect(container.querySelector('[data-frame-status="unreachable"]')).toBeInTheDocument()
    expect(container.textContent).toContain(FRAME_ORIGIN)

    fireEvent.click(getByText(`Open ${FRAME_ORIGIN}`))
    expect(open).toHaveBeenCalledWith(`${FRAME_ORIGIN}/health`, '_blank', 'noopener,noreferrer')

    fireEvent.click(getByText('Retry'))
    expect(useProjectTabsStore.getState().tabs[0].frameStatus).toBe('pending')
  })

  it('reports a server without a frame listener', () => {
    setTab({ frameStatus: 'unavailable' })
    const { container } = renderWorkspace()
    expect(container.querySelector('[data-frame-status="unavailable"]')).toBeInTheDocument()
    expect(container.textContent).toContain('Project tabs are unavailable')
  })
})
