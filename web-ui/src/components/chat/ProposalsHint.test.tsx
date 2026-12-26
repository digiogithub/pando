import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import api from '@pando/client/services/api'
import { useSkillProposalsStore } from '@pando/client/stores/skillProposalsStore'
import ProposalsHint from './ProposalsHint'

describe('ProposalsHint', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    useSkillProposalsStore.setState({ pending: 0, newCount: 0 })
  })

  it('stays hidden when nothing new arrived', async () => {
    const get = vi.spyOn(api, 'get').mockResolvedValue({ pending: 2, new: 0 } as never)
    render(<MemoryRouter><ProposalsHint /></MemoryRouter>)
    await waitFor(() => expect(get).toHaveBeenCalledWith('/api/v1/skills/proposals/count'))
    await waitFor(() => expect(useSkillProposalsStore.getState().pending).toBe(2))
    expect(screen.queryByTestId('proposals-hint')).not.toBeInTheDocument()
  })

  it('shows the pending count and acknowledges on dismiss', async () => {
    vi.spyOn(api, 'get').mockResolvedValue({ pending: 3, new: 1 } as never)
    const post = vi.spyOn(api, 'post').mockResolvedValue({ ok: true } as never)
    render(<MemoryRouter><ProposalsHint /></MemoryRouter>)
    const hint = await screen.findByTestId('proposals-hint')
    expect(hint).toHaveTextContent('3 skill proposals pending')
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }))
    expect(post).toHaveBeenCalledWith('/api/v1/skills/proposals/seen', {})
    expect(screen.queryByTestId('proposals-hint')).not.toBeInTheDocument()
  })
})
