import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, fireEvent, waitFor, renderHook } from '@testing-library/react'

const get = vi.fn()
const put = vi.fn()
vi.mock('@pando/client/services/api', () => ({
  default: { get: (...a: unknown[]) => get(...a), put: (...a: unknown[]) => put(...a) },
}))

import ModeSwitcher from './ModeSwitcher'
import { usePickerState } from '@/utils/modePicker'
import { useModesStore } from '@pando/client/stores/modesStore'
import { useSessionStore } from '@pando/client/stores/sessionStore'
import { useUIPolicyStore } from '@pando/client/stores/uiPolicyStore'
import { EMPTY_UI_POLICY } from '@pando/client/services/uiPolicy'

const modes = [
  { id: 'code', label: 'Code', description: 'Work on code' },
  { id: 'write', label: 'Write', description: 'Draft text' },
]

beforeEach(() => {
  get.mockReset()
  put.mockReset()
  get.mockResolvedValue({ available: false, modes: [], default: '', userDefault: '', selected: '' })
  useSessionStore.setState({ activeSessionId: 's1' })
  useModesStore.setState({ loaded: true, available: true, modes, selected: 'code', userDefault: '' })
  useUIPolicyStore.setState({ policy: EMPTY_UI_POLICY, loaded: true })
})

describe('ModeSwitcher', () => {
  it('lists labels and descriptions only and selects for the session', async () => {
    put.mockResolvedValue({ available: true, modes, default: 'code', userDefault: '', selected: 'write' })
    render(<ModeSwitcher />)
    expect(screen.getByText('Code')).toBeInTheDocument()
    expect(screen.getByText('Draft text')).toBeInTheDocument()
    fireEvent.click(screen.getByTestId('mode-write'))
    await waitFor(() => expect(put).toHaveBeenCalledWith('/api/v1/modes/active', { sessionId: 's1', mode: 'write' }))
    await waitFor(() => expect(useModesStore.getState().selected).toBe('write'))
  })

  it('stores the user default when there is no session yet', async () => {
    useSessionStore.setState({ activeSessionId: null })
    put.mockResolvedValue({ available: true, modes, default: 'code', userDefault: 'write', selected: 'write' })
    render(<ModeSwitcher />)
    fireEvent.click(screen.getByTestId('mode-write'))
    await waitFor(() => expect(put).toHaveBeenCalledWith('/api/v1/modes/default', { mode: 'write' }))
  })
})

describe('usePickerState', () => {
  it('offers the mode picker when modes exist', () => {
    const { result } = renderHook(() => usePickerState())
    expect(result.current).toMatchObject({ kind: 'mode', label: 'Code' })
  })

  it('offers the model picker on a plain Pando', () => {
    get.mockResolvedValue({ available: false, modes: [], default: '', userDefault: '', selected: '' })
    useModesStore.setState({ available: false, modes: [], selected: '' })
    const { result } = renderHook(() => usePickerState())
    expect(result.current.kind).toBe('model')
  })

  it('drops the model picker when the coder model is hidden (CORE-19)', () => {
    useModesStore.setState({ available: false, modes: [], selected: '' })
    useUIPolicyStore.setState({ policy: { ...EMPTY_UI_POLICY, hiddenSections: ['agents.coder.model'] }, loaded: true })
    const { result } = renderHook(() => usePickerState())
    expect(result.current).toMatchObject({ kind: 'none', label: '', modelHidden: true })
  })
})
