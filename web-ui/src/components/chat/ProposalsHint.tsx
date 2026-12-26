import { useEffect } from 'react'
import { useNavigate } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useSkillProposalsStore } from '@pando/client/stores/skillProposalsStore'
import { useUIPolicyStore } from '@pando/client/stores/uiPolicyStore'
import { routeHidden } from '@pando/client/services/uiPolicy'
import { IconButton } from '@/components/ui'
import { Sparkles, X } from '@/components/ui/icons'
import { interpolate } from '@/utils/interpolate'

export const PROPOSALS_REVIEW_PATH = '/evaluator?tab=proposals'

/**
 * Quiet notice on a new (empty) chat when skill proposals arrived since the
 * user last looked: "N skill proposals pending — review". Display-only: it is
 * never part of the conversation sent to the model. Dismissing it or opening
 * the review acknowledges the proposals (POST /api/v1/skills/proposals/seen).
 */
export default function ProposalsHint() {
  const { t } = useTranslation()
  const navigate = useNavigate()
  const newCount = useSkillProposalsStore((s) => s.newCount)
  const pending = useSkillProposalsStore((s) => s.pending)
  const fetchCount = useSkillProposalsStore((s) => s.fetchCount)
  const markSeen = useSkillProposalsStore((s) => s.markSeen)
  const hidden = useUIPolicyStore((s) => routeHidden(s.policy.hiddenRoutes, '/evaluator'))

  // A new session is the moment to check: refresh instead of waiting for the poll.
  useEffect(() => {
    if (!hidden) void fetchCount()
  }, [fetchCount, hidden])

  if (hidden || newCount <= 0) return null
  const count = Math.max(pending, newCount)

  return (
    <div className="chat-column">
      <div className="chat-proposals-hint" role="status" data-testid="proposals-hint">
        <Sparkles size={13} className="chat-proposals-hint-icon" aria-hidden="true" />
        <span>
          {interpolate(
            t('proposals.hint', { defaultValue: '{{count}} skill proposals pending', count }),
            { count },
          )}
          {' — '}
          <button
            type="button"
            className="chat-proposals-hint-link"
            onClick={() => {
              void markSeen()
              navigate(PROPOSALS_REVIEW_PATH)
            }}
          >
            {t('proposals.review', 'review')}
          </button>
        </span>
        <IconButton
          size="sm"
          aria-label={t('proposals.dismiss', 'Dismiss')}
          icon={<X size={12} />}
          onClick={() => void markSeen()}
        />
      </div>
    </div>
  )
}
