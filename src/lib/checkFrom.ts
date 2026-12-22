import type { Machine, MachineChecks, MonitorType } from '../api/types'

const TYPES: MonitorType[] = ['http', 'tcp', 'ping', 'dns']

/** Types an agent can check; the rest need something only Farranest has. */
export const checkableFrom = (type: MonitorType) => TYPES.includes(type)

type Row = Pick<Machine, 'id' | 'name' | 'status' | 'checks'>
export type Unavailable = { id: number; name: string; why: Exclude<MachineChecks, 'ready'> }

/**
 * Machines to offer and the ones that can't check, with the reason. The one
 * already chosen stays selectable whatever its state, so saving the form
 * doesn't move the check. A machine nobody approved yet is left out.
 */
export function checkFromChoices<T extends Row>(machines: T[], chosen: number): { offered: T[]; unavailable: Unavailable[] } {
  const known = machines.filter((m) => m.status !== 'pending')
  return {
    offered: known.filter((m) => m.checks === 'ready' || m.id === chosen),
    unavailable: known.flatMap((m) => (m.checks === 'ready' ? [] : [{ id: m.id, name: m.name, why: m.checks }])),
  }
}
