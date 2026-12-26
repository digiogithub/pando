import '@testing-library/jest-dom/vitest'
import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import type { SkillProposal } from '@pando/client/types'
import { ProposalsList } from './ProposalsList'

const proposals: SkillProposal[] = [
  {
    id: 'p1',
    kind: 'patch',
    skill: 'go-testing',
    skill_path: '/skills/go-testing/SKILL.md',
    status: 'pending',
    origin: 'judge',
    confidence: 0.82,
    created: '2026-12-26T10:00:00Z',
    rationale: 'Run the race detector in CI.',
    diff: '--- a/SKILL.md\n+++ b/SKILL.md\n@@ -1,2 +1,2 @@\n ctx line\n-go test ./...\n+go test -race ./...\n',
    path: '/proposals/p1.json',
  },
  {
    id: 'p2',
    kind: 'retire',
    skill: 'old-rule',
    skill_path: '/skills/old-rule/SKILL.md',
    status: 'applied',
    origin: 'sweeper',
    created: '2026-12-25T09:00:00Z',
    diff: '',
    path: '/proposals/p2.json',
  },
]

describe('ProposalsList', () => {
  it('renders rows with kind, skill, origin, confidence and rationale', () => {
    render(<ProposalsList proposals={proposals} filter="all" pending={1} onFilterChange={() => {}} />)
    const rows = screen.getAllByTestId('proposal-row')
    expect(rows).toHaveLength(2)
    expect(rows[0]).toHaveTextContent('patch')
    expect(rows[0]).toHaveTextContent('go-testing')
    expect(rows[0]).toHaveTextContent('judge')
    expect(rows[0]).toHaveTextContent('conf. 82%')
    expect(rows[0]).toHaveTextContent('Run the race detector in CI.')
    expect(rows[1]).toHaveTextContent('retire')
    expect(rows[1]).toHaveTextContent('sweeper')
  })

  it('expands the unified diff with coloured +/- lines', () => {
    render(<ProposalsList proposals={proposals} filter="all" pending={1} onFilterChange={() => {}} />)
    const row = screen.getAllByTestId('proposal-row')[0]
    expect(within(row).queryByTestId('unified-diff')).not.toBeInTheDocument()
    fireEvent.click(within(row).getByRole('button', { name: 'Show diff' }))
    const diff = within(row).getByTestId('unified-diff')
    const kinds = Array.from(diff.children).map((el) => el.getAttribute('data-kind'))
    expect(kinds).toEqual(['meta', 'meta', 'hunk', 'ctx', 'del', 'add'])
  })

  it('offers apply/reject only on pending proposals and reports the choice', () => {
    const onApply = vi.fn()
    const onReject = vi.fn()
    render(
      <ProposalsList
        proposals={proposals}
        filter="all"
        pending={1}
        onFilterChange={() => {}}
        onApply={onApply}
        onReject={onReject}
        rowErrors={{ p1: 'proposal is stale' }}
      />,
    )
    const [pendingRow, appliedRow] = screen.getAllByTestId('proposal-row')
    expect(within(appliedRow).queryByRole('button', { name: 'Apply' })).not.toBeInTheDocument()
    fireEvent.click(within(pendingRow).getByRole('button', { name: 'Apply' }))
    fireEvent.click(within(pendingRow).getByRole('button', { name: 'Reject' }))
    expect(onApply).toHaveBeenCalledWith(proposals[0])
    expect(onReject).toHaveBeenCalledWith(proposals[0])
    expect(within(pendingRow).getByRole('alert')).toHaveTextContent('proposal is stale')
  })

  it('changes the status filter and shows an empty state', () => {
    const onFilterChange = vi.fn()
    render(<ProposalsList proposals={[]} filter="pending" pending={0} onFilterChange={onFilterChange} />)
    expect(screen.getByText('No proposals')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('radio', { name: 'stale' }))
    expect(onFilterChange).toHaveBeenCalledWith('stale')
  })
})
