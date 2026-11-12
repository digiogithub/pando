import { useEffect } from 'react'
import { useModesStore } from '@pando/client/stores/modesStore'
import { useUIPolicyStore } from '@pando/client/stores/uiPolicyStore'
import { useSessionStore } from '@pando/client/stores/sessionStore'
import { useActiveModelLabel } from '@/utils/modelLabel'

/** Configuration path whose UI-policy visibility decides whether models are shown (CORE-19). */
export const CODER_MODEL_PATH = 'agents.coder.model'

export type PickerKind = 'mode' | 'model' | 'none'

/**
 * Decides what the chat surfaces offer: the mode picker when an extension
 * offers modes, the model picker otherwise, and nothing when the policy hides
 * the coder model. `label` is the text of the chip.
 */
export function usePickerState(): { kind: PickerKind; label: string; modelHidden: boolean } {
  const sessionId = useSessionStore((s) => s.activeSessionId)
  const modes = useModesStore()
  const policyLoaded = useUIPolicyStore((s) => s.loaded)
  const modelHidden = useUIPolicyStore((s) => s.isHidden(CODER_MODEL_PATH))
  const modelLabel = useActiveModelLabel()

  useEffect(() => {
    void modes.load(sessionId)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sessionId])
  useEffect(() => {
    if (!policyLoaded) void useUIPolicyStore.getState().load()
  }, [policyLoaded])

  if (modes.available) {
    const current = modes.modes.find((m) => m.id === modes.selected) ?? modes.modes[0]
    return { kind: 'mode', label: current?.label ?? '', modelHidden }
  }
  if (modelHidden) return { kind: 'none', label: '', modelHidden }
  return { kind: 'model', label: modelLabel, modelHidden }
}
