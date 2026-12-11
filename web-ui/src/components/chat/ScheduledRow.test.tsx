import '@testing-library/jest-dom/vitest'
import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import { ScheduledRow } from './ChatInfoSidebar'

describe('ScheduledRow', () => {
  it('shows id, schedule and prompt and cancels on click', () => {
    const onCancel = vi.fn()
    render(
      <ScheduledRow
        cron={{
          id: 'ab12cd34', schedule: 'every 5 minutes', prompt: 'check the build', recurring: true,
          created_at: '2026-12-11T10:00:00Z', next_fire: '2026-12-11T10:05:00Z',
        }}
        nextLabel="Next"
        cancelLabel="Cancel scheduled task"
        onCancel={onCancel}
      />,
    )
    const row = screen.getByTestId('scheduled-row')
    expect(row).toHaveTextContent('ab12cd34')
    expect(row).toHaveTextContent('every 5 minutes')
    expect(row).toHaveTextContent('check the build')
    fireEvent.click(screen.getByRole('button', { name: 'Cancel scheduled task' }))
    expect(onCancel).toHaveBeenCalledTimes(1)
  })
})
