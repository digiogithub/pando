import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, waitFor } from '@testing-library/react'

const get = vi.fn()

vi.mock('@pando/client/services/api', () => ({
  default: { get: (...a: unknown[]) => get(...a), getToken: () => null },
  getBaseURL: () => '',
}))

import RestartNotice from './RestartNotice'
import { useConfigEventsStore } from '@pando/client/stores/configEventsStore'

beforeEach(() => {
  get.mockReset()
  useConfigEventsStore.setState({ restartRequired: false })
})

describe('RestartNotice', () => {
  it('shows nothing while no restart is pending', async () => {
    get.mockResolvedValue({ required: false })
    const { container } = render(<RestartNotice />)
    await waitFor(() => expect(get).toHaveBeenCalledWith('/api/v1/config/restart'))
    expect(container).toBeEmptyDOMElement()
  })

  it('shows the notice when the server reports a pending restart', async () => {
    get.mockResolvedValue({ required: true, since: '2026-11-12T10:00:00Z' })
    render(<RestartNotice />)
    expect(await screen.findByRole('status')).toBeInTheDocument()
  })

  it('shows the notice when a restart_required event arrived', () => {
    get.mockResolvedValue({ required: false })
    useConfigEventsStore.setState({ restartRequired: true })
    render(<RestartNotice />)
    expect(screen.getByRole('status')).toBeInTheDocument()
  })

  it('stays quiet on a server without the endpoint', async () => {
    get.mockRejectedValue(new Error('404'))
    const { container } = render(<RestartNotice />)
    await waitFor(() => expect(get).toHaveBeenCalled())
    expect(container).toBeEmptyDOMElement()
  })
})
