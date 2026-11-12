import { useEffect, useCallback } from 'react'
import { useTranslation } from 'react-i18next'
import { useLayoutStore } from '@pando/client/stores/layoutStore'
import { useModesStore } from '@pando/client/stores/modesStore'
import { useSessionStore } from '@pando/client/stores/sessionStore'
import { useToastStore } from '@pando/client/stores/toastStore'
import { IconButton } from '@/components/ui'
import { Circle, CircleCheck, X } from '@/components/ui/icons'
import '@/styles/overlays.css'

/**
 * Operating mode picker. It lists the modes the extension offers by name and
 * one-line description, and never shows the model behind them. It takes the
 * place of the model switcher whenever modes exist.
 */
export default function ModeSwitcher() {
  const { t } = useTranslation()
  const setModelSwitcherOpen = useLayoutStore((s) => s.setModelSwitcherOpen)
  const { modes, selected, select } = useModesStore()
  const addToast = useToastStore((s) => s.addToast)
  const close = useCallback(() => setModelSwitcherOpen(false), [setModelSwitcherOpen])

  const pick = useCallback(
    async (id: string, label: string) => {
      try {
        await select(id, useSessionStore.getState().activeSessionId)
        addToast(t('modes.switched', { mode: label }), 'success')
        close()
      } catch {
        addToast(t('modes.switchFailed'), 'error')
      }
    },
    [select, addToast, close, t],
  )

  useEffect(() => {
    const handler = (e: KeyboardEvent) => {
      if (e.key === 'Escape') close()
    }
    window.addEventListener('keydown', handler)
    return () => window.removeEventListener('keydown', handler)
  }, [close])

  return (
    <div className="ovl-scrim" onClick={close}>
      <div className="ovl-panel ovl-panel--narrow" onClick={(e) => e.stopPropagation()}>
        <div className="ovl-header">
          <span className="ovl-header-title">{t('modes.title')}</span>
          <IconButton aria-label={t('modes.close')} icon={<X size={14} />} onClick={close} />
        </div>
        <div className="ovl-list">
          {modes.length === 0 ? (
            <div className="ovl-empty">{t('modes.empty')}</div>
          ) : (
            modes.map((mode) => {
              const active = mode.id === selected
              return (
                <div
                  key={mode.id}
                  data-testid={`mode-${mode.id}`}
                  data-active={active ? 'true' : undefined}
                  onClick={() => void pick(mode.id, mode.label)}
                  className="ovl-item ovl-model-row"
                >
                  <span className={active ? 'ovl-model-radio ovl-model-radio--active' : 'ovl-model-radio'}>
                    {active ? <CircleCheck size={15} /> : <Circle size={10} />}
                  </span>
                  <div className="ovl-model-info">
                    <div className={active ? 'ovl-model-name ovl-model-name--active' : 'ovl-model-name'}>{mode.label}</div>
                    {mode.description && <div className="ovl-model-desc">{mode.description}</div>}
                  </div>
                </div>
              )
            })
          )}
        </div>
      </div>
    </div>
  )
}
