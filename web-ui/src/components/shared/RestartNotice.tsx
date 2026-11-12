import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import api from '@pando/client/services/api'
import { useConfigEventsStore } from '@pando/client/stores/configEventsStore'

interface RestartStatus {
  required: boolean
  since?: string
}

/** How often the shell re-reads the restart status. */
const POLL_MS = 30_000

/**
 * RestartNotice tells the user that a setting read only at start-up changed
 * and Pando has to be restarted for it to apply (CORE-21). It names no
 * setting: the same notice fits whichever one changed, and a managed
 * installation may not want its policy spelled out to the user.
 *
 * The configuration event stream only runs while the settings view is open,
 * so the notice reads GET /api/v1/config/restart itself, on mount and then
 * periodically, and also reacts at once to a restart_required event.
 */
export default function RestartNotice() {
  const { t } = useTranslation()
  const required = useConfigEventsStore((s) => s.restartRequired)
  const setRequired = useConfigEventsStore((s) => s.setRestartRequired)

  useEffect(() => {
    let cancelled = false
    const check = async () => {
      try {
        const status = await api.get<RestartStatus>('/api/v1/config/restart')
        if (!cancelled && status?.required) setRequired(true)
      } catch {
        // An older server has no such endpoint; there is nothing to show.
      }
    }
    void check()
    const timer = window.setInterval(() => void check(), POLL_MS)
    return () => {
      cancelled = true
      window.clearInterval(timer)
    }
  }, [setRequired])

  if (!required) return null
  return (
    <div className="banner banner--soft-warning" role="status">
      <span className="banner-message">{t('common.restartRequired')}</span>
    </div>
  )
}
