import { useCallback, useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { BrandMark } from '@/components/brand'
import { Button, Card } from '@/components/ui'
import { runGateAction, safeHref } from '@pando/client/services/gate'
import { useGateStore } from '@pando/client/stores/gateStore'
import '@/styles/gate.css'

/** How often the screen asks the host whether the gate opened. */
const POLL_MS = 2000

/**
 * The screen shown while an extension keeps the host closed (CORE-27): the
 * extension's own title and message, a link to open when there is one, and the
 * button that starts the step. Nothing else is reachable behind it. It polls
 * the gate and the app takes over by itself when the gate opens.
 */
export default function GateScreen() {
  const { t } = useTranslation()
  const gate = useGateStore((s) => s.gate)
  const refresh = useGateStore((s) => s.refresh)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  useEffect(() => {
    const id = setInterval(() => void refresh(), POLL_MS)
    return () => clearInterval(id)
  }, [refresh])

  const act = useCallback(async () => {
    if (!gate.action) return
    setBusy(true)
    setError('')
    try {
      await runGateAction(gate.action)
      await refresh()
    } catch {
      setError(t('gate.actionFailed', 'That could not be started. Try again.'))
    } finally {
      setBusy(false)
    }
  }, [gate.action, refresh, t])

  const href = safeHref(gate.link)

  return (
    <div className="gate-shell" role="main">
      <Card elevated padding="lg" className="gate-card">
        <div className="gate-mark">
          <BrandMark tile size={48} title="Pando" />
        </div>
        <h3 className="gate-title">{gate.title || t('gate.defaultTitle', 'Not available yet')}</h3>
        {gate.message && <p className="gate-message">{gate.message}</p>}

        {href && (
          <a className="gate-link" href={href} target="_blank" rel="noopener noreferrer">
            {t('gate.openLink', 'Open the page')}
          </a>
        )}
        {gate.action && (
          <Button variant="primary" onClick={() => void act()} disabled={busy}>
            {gate.action.label}
          </Button>
        )}
        {error && <div className="gate-error">{error}</div>}
        <p className="gate-hint">{t('gate.hint', 'This screen updates by itself.')}</p>
      </Card>
    </div>
  )
}
