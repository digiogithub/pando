import api from './api'

/**
 * The start-up gate (CORE-27): an extension can keep the host closed until it
 * says the installation may be used, for example until a person has signed in.
 * While it is closed the host refuses everything except a short allowlist of
 * routes, and this is what the shell reads to show a screen instead.
 */

/** A button the extension lets the shell show to start the step. */
export interface GateAction {
  label: string
  /** An extension route (under /api/ext/) the shell POSTs to. */
  route: string
}

export interface GateState {
  ready: boolean
  /** Stable, machine-readable code for why the gate is closed. */
  reason?: string
  title?: string
  message?: string
  link?: string
  action?: GateAction
}

/** The state of a host with no gate: open. */
export const OPEN_GATE: GateState = { ready: true }

/** The error code the host puts in the body of a refusal. */
export const GATE_CLOSED_CODE = 'startup_gate_closed'

/**
 * Reads the body of a refused request. It returns the gate state when the body
 * is the host's start-up gate refusal, and null for any other 403.
 */
export function parseGateRefusal(body: string): GateState | null {
  try {
    const parsed = JSON.parse(body) as Partial<GateState> & { error?: string }
    if (parsed.error !== GATE_CLOSED_CODE) return null
    return { ...parsed, ready: false }
  } catch {
    return null
  }
}

/**
 * The state the host reports. A host that predates the gate has no such route,
 * and a failure to ask must not lock anybody out: the host refuses guarded
 * requests itself, and a refusal brings the gate screen up (see api.ts).
 */
export async function fetchGateStatus(): Promise<GateState> {
  try {
    const state = await api.get<GateState>('/api/v1/gate/status')
    return state && typeof state.ready === 'boolean' ? state : OPEN_GATE
  } catch {
    return OPEN_GATE
  }
}

/** Starts the step an action offers. Only the extension's own routes are open. */
export async function runGateAction(action: GateAction): Promise<void> {
  if (!action.route.startsWith('/api/ext/')) {
    throw new Error('gate action outside the extension routes')
  }
  await api.post(action.route, {})
}

/**
 * An address safe to put in a link: http(s) only. The link comes from an
 * extension, and a javascript: URL in an anchor would run in the shell.
 */
export function safeHref(link: string | undefined): string | null {
  if (!link) return null
  try {
    const url = new URL(link)
    return url.protocol === 'https:' || url.protocol === 'http:' ? url.toString() : null
  } catch {
    return null
  }
}
