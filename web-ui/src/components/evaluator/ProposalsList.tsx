import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { format } from 'date-fns'
import type { SkillProposal } from '@pando/client/types'
import {
  useSkillProposalsStore,
  type SkillProposalFilter,
} from '@pando/client/stores/skillProposalsStore'
import { useToastStore } from '@pando/client/stores/toastStore'
import { Badge, Button, SegmentedControl, Spinner } from '@/components/ui'
import type { BadgeTone } from '@/components/ui'
import { ChevronDown, ChevronRight, CircleAlert } from '@/components/ui/icons'
import EmptyState from '@/components/shared/EmptyState'
import UnifiedDiff from '@/components/shared/UnifiedDiff'
import { useDialogs } from '@/components/shared/useDialogs'
import { interpolate } from '@/utils/interpolate'

const PROPOSAL_FILTERS: SkillProposalFilter[] = ['pending', 'applied', 'rejected', 'stale', 'rolled_back', 'all']

const KIND_TONE: Record<string, BadgeTone> = {
  patch: 'info',
  new_skill: 'success',
  retire: 'danger',
}

const STATUS_TONE: Record<string, BadgeTone> = {
  pending: 'warning',
  applied: 'success',
  rejected: 'neutral',
  stale: 'danger',
  rolled_back: 'neutral',
}

function formatCreated(created: string): string {
  const d = new Date(created)
  return Number.isNaN(d.getTime()) ? created : format(d, 'yyyy-MM-dd HH:mm')
}

interface ProposalRowProps {
  proposal: SkillProposal
  busy: boolean
  disabled: boolean
  error?: string
  onApply?: (p: SkillProposal) => void
  onReject?: (p: SkillProposal) => void
}

export function ProposalRow({ proposal, busy, disabled, error, onApply, onReject }: ProposalRowProps) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const Chevron = open ? ChevronDown : ChevronRight
  const pending = proposal.status === 'pending'

  return (
    <div className="flex flex-col gap-1.5 border-b border-border px-4 py-3" data-testid="proposal-row">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <Badge tone={KIND_TONE[proposal.kind] ?? 'neutral'}>
            {t(`proposals.kind.${proposal.kind}`, proposal.kind)}
          </Badge>
          <span className="is-ellipsis overflow-hidden whitespace-nowrap font-mono text-xs font-semibold text-fg" title={proposal.skill_path}>
            {proposal.skill}
          </span>
        </div>
        <div className="flex flex-shrink-0 flex-wrap items-center gap-1.5 text-xs text-muted">
          <Badge tone={STATUS_TONE[proposal.status] ?? 'neutral'}>
            {t(`proposals.status.${proposal.status}`, proposal.status)}
          </Badge>
          <Badge outline>{t(`proposals.origin.${proposal.origin}`, proposal.origin)}</Badge>
          {typeof proposal.confidence === 'number' && (
            <Badge>
              {interpolate(
                t('proposals.confidence', { defaultValue: 'conf. {{value}}%', value: Math.round(proposal.confidence * 100) }),
                { value: Math.round(proposal.confidence * 100) },
              )}
            </Badge>
          )}
          <span title={proposal.created}>{formatCreated(proposal.created)}</span>
        </div>
      </div>

      {proposal.rationale && <p className="text-xs leading-snug text-muted">{proposal.rationale}</p>}

      <div className="flex flex-wrap items-center gap-2 pt-1">
        <Button
          size="sm"
          variant="ghost"
          icon={<Chevron size={14} />}
          aria-expanded={open}
          onClick={() => setOpen((v) => !v)}
        >
          {open ? t('proposals.hideDiff', 'Hide diff') : t('proposals.showDiff', 'Show diff')}
        </Button>
        {pending && onApply && (
          <Button size="sm" variant="primary" loading={busy} disabled={disabled} onClick={() => onApply(proposal)}>
            {t('proposals.apply', 'Apply')}
          </Button>
        )}
        {pending && onReject && (
          <Button size="sm" variant="ghost" disabled={disabled || busy} onClick={() => onReject(proposal)}>
            {t('proposals.reject', 'Reject')}
          </Button>
        )}
      </div>

      {error && (
        <div className="flex items-start gap-1.5 text-xs text-danger" role="alert">
          <CircleAlert size={13} className="mt-0.5 flex-shrink-0" />
          <span>{error}</span>
        </div>
      )}

      {open &&
        (proposal.diff ? (
          <UnifiedDiff diff={proposal.diff} className="mt-1 max-h-96" />
        ) : (
          <p className="text-xs italic text-muted">{t('proposals.noDiff', 'No diff available.')}</p>
        ))}
    </div>
  )
}

export interface ProposalsListProps {
  proposals: SkillProposal[]
  filter: SkillProposalFilter
  pending: number
  loading?: boolean
  error?: string | null
  busyId?: string | null
  rowErrors?: Record<string, string>
  onFilterChange: (filter: SkillProposalFilter) => void
  onApply?: (p: SkillProposal) => void
  onReject?: (p: SkillProposal) => void
}

/** Presentational list of skill proposals with a status filter. */
export function ProposalsList({
  proposals, filter, pending, loading, error, busyId, rowErrors, onFilterChange, onApply, onReject,
}: ProposalsListProps) {
  const { t } = useTranslation()
  const items = PROPOSAL_FILTERS.map((f) => ({
    value: f,
    label:
      t(`proposals.filter.${f}`, f === 'rolled_back' ? 'rolled back' : f) +
      (f === 'pending' && pending > 0 ? ` (${pending})` : ''),
  }))

  return (
    <div className="flex min-w-[280px] flex-1 flex-col overflow-hidden rounded-md border border-border">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-border bg-shell px-4 py-2.5 text-sm font-semibold text-fg">
        <span>{t('proposals.title', 'Skill proposals')}</span>
        <SegmentedControl
          size="sm"
          aria-label={t('proposals.filterLabel', 'Filter by status')}
          value={filter}
          onChange={onFilterChange}
          items={items}
        />
      </div>

      {error && (
        <div className="flex items-start gap-1.5 px-4 py-2 text-xs text-danger" role="alert">
          <CircleAlert size={13} className="mt-0.5 flex-shrink-0" />
          <span>{error}</span>
        </div>
      )}

      {loading && proposals.length === 0 ? (
        <div className="flex flex-1 items-center justify-center py-8">
          <Spinner size={22} />
        </div>
      ) : proposals.length === 0 ? (
        <EmptyState
          title={t('proposals.emptyTitle', 'No proposals')}
          description={t(
            'proposals.emptyDescription',
            'Proposed changes to SKILL.md skills appear here for review. Nothing changes until you apply one.',
          )}
        />
      ) : (
        <div className="flex-1 overflow-y-auto">
          {proposals.map((p) => (
            <ProposalRow
              key={p.id}
              proposal={p}
              busy={busyId === p.id}
              disabled={!!busyId}
              error={rowErrors?.[p.id]}
              onApply={onApply}
              onReject={onReject}
            />
          ))}
        </div>
      )}
    </div>
  )
}

/** Store-backed proposals panel: loads the list, confirms and runs apply/reject. */
export default function ProposalsPanel() {
  const { t } = useTranslation()
  const { proposals, filter, pending, loading, error, busyId, fetchProposals, markSeen, apply, reject } =
    useSkillProposalsStore()
  const { confirm, dialogs } = useDialogs()
  const [rowErrors, setRowErrors] = useState<Record<string, string>>({})
  const addToast = useToastStore((s) => s.addToast)

  useEffect(() => {
    void fetchProposals()
    // Opening the review acknowledges the pending proposals.
    void markSeen()
  }, [fetchProposals, markSeen])

  const run = async (p: SkillProposal, action: 'apply' | 'reject') => {
    const ok = await confirm(
      action === 'apply'
        ? {
            title: t('proposals.confirmApplyTitle', 'Apply proposal?'),
            message: interpolate(
              t('proposals.confirmApplyMessage', {
                defaultValue: 'The change is written to {{skill}}. It can be rolled back later from the ledger.',
                skill: p.skill,
              }),
              { skill: p.skill },
            ),
            confirmLabel: t('proposals.apply', 'Apply'),
          }
        : {
            title: t('proposals.confirmRejectTitle', 'Reject proposal?'),
            message: interpolate(
              t('proposals.confirmRejectMessage', { defaultValue: 'The proposal for {{skill}} is discarded.', skill: p.skill }),
              { skill: p.skill },
            ),
            confirmLabel: t('proposals.reject', 'Reject'),
            dangerous: true,
          },
    )
    if (!ok) return
    setRowErrors((prev) => {
      const next = { ...prev }
      delete next[p.id]
      return next
    })
    try {
      if (action === 'apply') await apply(p.id)
      else await reject(p.id)
      addToast(
        interpolate(
          action === 'apply'
            ? t('proposals.applied', { defaultValue: 'Applied the proposal for {{skill}}', skill: p.skill })
            : t('proposals.rejected', { defaultValue: 'Rejected the proposal for {{skill}}', skill: p.skill }),
          { skill: p.skill },
        ),
        'success',
      )
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      setRowErrors((prev) => ({ ...prev, [p.id]: message }))
      addToast(message, 'error')
    }
  }

  return (
    <>
      <ProposalsList
        proposals={proposals}
        filter={filter}
        pending={pending}
        loading={loading}
        error={error}
        busyId={busyId}
        rowErrors={rowErrors}
        onFilterChange={(f) => void fetchProposals(f)}
        onApply={(p) => void run(p, 'apply')}
        onReject={(p) => void run(p, 'reject')}
      />
      {dialogs}
    </>
  )
}
