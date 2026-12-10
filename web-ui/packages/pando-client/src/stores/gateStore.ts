import { create } from 'zustand'
import { registerGateClosedHandler } from '../services/api'
import { fetchGateStatus, OPEN_GATE, parseGateRefusal, type GateState } from '../services/gate'

interface GateStoreState {
  gate: GateState
  /** Asks the host for the gate state. A host with no gate answers open. */
  refresh: () => Promise<void>
  /** Records a state seen elsewhere (a refused request). */
  setGate: (gate: GateState) => void
}

/**
 * Holds the start-up gate state (CORE-27). It starts open: a host with no gate
 * never closes it, and a host with one is read on start and whenever a guarded
 * request is refused.
 */
export const useGateStore = create<GateStoreState>((set) => ({
  gate: OPEN_GATE,
  refresh: async () => {
    set({ gate: await fetchGateStatus() })
  },
  setGate: (gate) => set({ gate }),
}))

// A refused request brings the gate screen up without waiting for the next poll.
registerGateClosedHandler((body) => {
  const state = parseGateRefusal(body)
  if (!state) return false
  useGateStore.getState().setGate(state)
  return true
})
