import { useEffect } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useTranslation } from 'react-i18next'
import { useEvaluatorStore } from '@pando/client/stores/evaluatorStore'
import { useSkillProposalsStore } from '@pando/client/stores/skillProposalsStore'
import { Spinner, Tabs } from '@/components/ui'
import MetricsCards from './MetricsCards'
import UCBRankingTable from './UCBRankingTable'
import SkillsList from './SkillsList'
import SessionsList from './SessionsList'
import DoctorBanner from './DoctorBanner'
import DailyChart from './DailyChart'
import ProposalsPanel from './ProposalsList'

type SelfImprovementTab = 'variants' | 'proposals' | 'sessions'
const TABS: SelfImprovementTab[] = ['variants', 'proposals', 'sessions']

export default function SelfImprovementView() {
  const { metrics, sections, skills, sessions, doctor, loading, fetchAll, reviewSkill } = useEvaluatorStore()
  const { t } = useTranslation()
  const pendingProposals = useSkillProposalsStore((s) => s.pending)
  // The tab lives in the URL (?tab=proposals) so the chat hint can link to it.
  const [params, setParams] = useSearchParams()
  const requested = params.get('tab') as SelfImprovementTab | null
  const tab: SelfImprovementTab = requested && TABS.includes(requested) ? requested : 'variants'
  const setTab = (next: SelfImprovementTab) => {
    setParams((prev) => {
      const p = new URLSearchParams(prev)
      if (next === 'variants') p.delete('tab')
      else p.set('tab', next)
      return p
    }, { replace: true })
  }

  useEffect(() => {
    fetchAll()
  }, [fetchAll])

  return (
    <div className="view">
      {/* Page title */}
      <div className="flex-shrink-0 px-6 pt-5">
        <h2 className="view-title">Self-Improvement</h2>
      </div>

      {loading && !metrics && sections.length === 0 ? (
        <div className="flex flex-1 items-center justify-center">
          <Spinner size={26} />
        </div>
      ) : (
        <>
          <DoctorBanner doctor={doctor} />

          {/* Metrics row */}
          <MetricsCards metrics={metrics} />
          {metrics?.daily && metrics.daily.length > 0 && <DailyChart daily={metrics.daily} />}

          <div className="mx-6 mt-3 flex-shrink-0">
            <Tabs
              aria-label="Self-improvement sections"
              value={tab}
              onChange={setTab}
              items={[
                { value: 'variants', label: 'Variants and skills' },
                {
                  value: 'proposals',
                  label:
                    t('proposals.title', 'Skill proposals') + (pendingProposals > 0 ? ` (${pendingProposals})` : ''),
                },
                { value: 'sessions', label: `Sessions (${sessions.length})` },
              ]}
            />
          </div>

          {/* Divider */}
          <div className="mx-6 h-px flex-shrink-0 bg-border" />

          {/* UCB table + skills list */}
          {tab === 'variants' ? (
            <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-4 pb-6 pt-4 md:flex-row md:overflow-hidden md:px-6">
              <UCBRankingTable sections={sections} />
              <SkillsList skills={skills} onReview={reviewSkill} />
            </div>
          ) : tab === 'proposals' ? (
            <div className="flex min-h-0 flex-1 flex-col overflow-hidden px-4 pb-6 pt-4 md:px-6">
              <ProposalsPanel />
            </div>
          ) : (
            <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4 pb-6 pt-4 md:px-6">
              <SessionsList sessions={sessions} />
            </div>
          )}
        </>
      )}
    </div>
  )
}
