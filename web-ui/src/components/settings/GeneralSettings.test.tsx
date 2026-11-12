import '@testing-library/jest-dom/vitest'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { render, screen, fireEvent, waitFor } from '@testing-library/react'

const get = vi.fn()
const put = vi.fn()
vi.mock('@pando/client/services/api', () => ({
  default: { get: (...a: unknown[]) => get(...a), put: (...a: unknown[]) => put(...a), post: vi.fn() },
  api: { get: (...a: unknown[]) => get(...a), put: (...a: unknown[]) => put(...a), post: vi.fn() },
}))
vi.mock('@/components/shared/ModelCombobox', () => ({
  default: () => <div data-testid="model-combobox" />,
}))

import GeneralSettings from './GeneralSettings'
import { useModesStore } from '@pando/client/stores/modesStore'
import { useSettingsStore } from '@pando/client/stores/settingsStore'

const modes = [
  { id: 'code', label: 'Code', description: 'Work on code' },
  { id: 'write', label: 'Write', description: 'Draft text' },
]

beforeEach(() => {
  get.mockReset()
  put.mockReset()
  // Settings and modes endpoints answer like a backend with nothing set.
  get.mockImplementation(async (url: string) => {
    if (url.startsWith('/api/v1/modes')) {
      return { available: true, modes, default: 'code', userDefault: '', selected: 'code' }
    }
    return {}
  })
  useSettingsStore.setState({ loading: false })
})

describe('GeneralSettings default operating mode', () => {
  it('offers the default mode by name and no model picker when modes exist', async () => {
    useModesStore.setState({ loaded: true, available: true, modes, selected: 'code', userDefault: '' })
    put.mockResolvedValue({ available: true, modes, default: 'code', userDefault: 'write', selected: 'code' })
    render(<GeneralSettings />)

    const select = (await screen.findByLabelText(/default operating mode/i)) as HTMLSelectElement
    expect(select.value).toBe('code')
    expect(screen.queryByTestId('model-combobox')).toBeNull()

    fireEvent.change(select, { target: { value: 'write' } })
    await waitFor(() => expect(put).toHaveBeenCalledWith('/api/v1/modes/default', { mode: 'write' }))
  })

  it('keeps the model picker on a plain Pando with no modes', async () => {
    get.mockImplementation(async (url: string) =>
      url.startsWith('/api/v1/modes') ? { available: false, modes: [], default: '', userDefault: '', selected: '' } : {},
    )
    useModesStore.setState({ loaded: true, available: false, modes: [], selected: '', userDefault: '' })
    render(<GeneralSettings />)
    expect(await screen.findByTestId('model-combobox')).toBeInTheDocument()
    expect(screen.queryByLabelText(/default operating mode/i)).toBeNull()
  })
})
