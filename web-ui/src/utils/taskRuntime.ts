import type { OrchestratorTask } from '@pando/client/types'

type RuntimeFields = Pick<OrchestratorTask, 'model' | 'persona' | 'effective_model' | 'effective_persona'>

/** Model the task ran with when known, else the requested model ('' when neither). */
export function taskDisplayModel(task: RuntimeFields): string {
  return (task.effective_model ?? '').trim() || (task.model ?? '').trim()
}

/** Persona the task ran with when known, else the requested persona ('' when neither). */
export function taskDisplayPersona(task: RuntimeFields): string {
  return (task.effective_persona ?? '').trim() || (task.persona ?? '').trim()
}

/**
 * The requested value to show next to the effective one, or '' when it is
 * unset or identical (so the panel only notes a real difference).
 */
export function requestedIfDifferent(shown: string, requested: string | undefined): string {
  const req = (requested ?? '').trim()
  return req && req !== shown ? req : ''
}
