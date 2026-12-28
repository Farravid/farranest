import type { ChatToolCall, CommandEnd } from '../api/types'

export const BLOCK_ARGS = ['script', 'plan', 'criteria', 'thresholds']

export interface CardArg {
  arg: string
  text: string
  /** A key of the texts instead of the text itself: a value of a closed list. */
  key?: string
  /** Several values of a closed list, each with its key. */
  list?: { key: string; text: string }[]
  /** Written by Farranest or a person, not a value to be read to the letter. */
  words: boolean
  block: boolean
}

/** What a call does, as a card tells it: names instead of ids where there is one. */
export function cardArgs(call: Pick<ChatToolCall, 'name' | 'args' | 'action'>): CardArg[] {
  if (call.name === 'run_command') return [] // its own block tells it all
  const edit = call.name === 'edit_app_config'
  // What it acts on goes first and the incident it is for last, whatever order they come in.
  const place = (k: string) => (k === 'incidentId' ? 2 : call.action?.names?.[k] ? 0 : 1)
  return Object.entries(call.args ?? {})
    .filter(([k]) => k !== 'idempotencyKey' && (!edit || k === 'container' || k === 'path')) // the diff shows the rest
    .sort(([a], [b]) => place(a) - place(b))
    .map(([arg, v]) => {
      const name = call.action?.names?.[arg]
      if (name) return { arg, text: name, words: true, block: false }
      if (typeof v === 'boolean') return { arg, text: String(v), key: v ? 'chat.val.yes' : 'chat.val.no', words: true, block: false }
      // What an agent may do alone is told by its name, as on the agent's page.
      if (arg === 'actions') {
        const ids = String(v).split(/[\s,]+/).filter(Boolean)
        return { arg, text: ids.join(', '), list: ids.map((id) => ({ key: `pilot.action.${id}`, text: id })), words: true, block: false }
      }
      const text = typeof v === 'string' ? v : Array.isArray(v) ? v.map(String).join(', ') : JSON.stringify(v)
      // Scripts keep their line breaks: flattened, a comment line hides the rest.
      const block = BLOCK_ARGS.includes(arg) || /[\r\n]/.test(text)
      return { arg, text, key: `chat.val.${arg}.${text}`, words: false, block }
    })
}

/** The machine whose command can be stopped from the card, while it runs. */
export function stoppable(call: Pick<ChatToolCall, 'name' | 'args' | 'state'>): number | null {
  const id = call.args?.machineId
  return call.name === 'run_command' && call.state === 'running' && typeof id === 'number' ? id : null
}

const page = (route: string) => (id: string) => route + encodeURIComponent(id)

/** How a command ended, in words: by itself, stopped by a person or stopped at its limit. */
export function howItEnded(end: Pick<CommandEnd, 'state' | 'exitCode' | 'seconds'>): { key: string; vars: Record<string, number>; ok: boolean } {
  const vars = { seconds: end.seconds, code: end.exitCode ?? 0 }
  if (end.state === 'stopped') return { key: 'cmd.end.stopped', vars, ok: false }
  if (end.state === 'timeout') return { key: 'cmd.end.timeout', vars, ok: false }
  if (end.state === 'done' && end.exitCode != null) return { key: 'cmd.end.done', vars, ok: end.exitCode === 0 }
  return { key: 'cmd.end.unknown', vars, ok: false }
}

/** The title over a followed command that is over: one that never ran has no end. */
export const endTitle = (end?: CommandEnd | null) => (end ? 'pcmd.end.title' : 'pcmd.end.notRun')

/** Longer than this, what a command printed starts folded. */
export const longOutput = (text: string) => text.length > 800 || text.split('\n').length > 12

/** Why a proposed command can't be run, when trying again won't change it. */
export const keepsRefusing = (code: string) => code === 'commands_off' || code === 'read_only'

/** Where the state of each thing is seen, by the kind of the target. */
const BY_TARGET: Record<string, [string, (id: string) => string]> = {
  container: ['chat.look.container', page('/containers/')],
  unit: ['chat.look.unit', (id) => page('/infrastructure/machines/')(id.split(':')[0])],
  machine: ['chat.look.machine', page('/infrastructure/machines/')],
  monitor: ['chat.look.monitor', page('/monitors/')],
  window: ['chat.look.maintenance', () => '/monitors/maintenance'],
  incident: ['chat.look.incident', () => '/monitors/incidents'],
  device: ['chat.look.device', page('/infrastructure/network/')],
}

/** What a person looks at to know whether a change that was cut was done. */
export function whatToLookAt(call: Pick<ChatToolCall, 'name' | 'args' | 'targets'>): { key: string; to: string } {
  const [kind, id] = split(call.targets?.[0] ?? '')
  const arg = (k: string) => String(call.args?.[k] ?? '')
  const job = page('/automation/tasks/')
  // A task and the job it runs as have different numbers. The page of the task links to its job.
  const task = (id: string) => `${job(id)}/edit`
  if (kind === 'container' && ['apply_update', 'revert_update', 'skip_update'].includes(call.name)) return { key: 'chat.look.update', to: `/containers/${encodeURIComponent(id)}/update` }
  if (call.name === 'edit_app_config') return { key: 'chat.look.file', to: page('/containers/')(id) }
  if (call.name === 'open_maintenance') return { key: 'chat.look.maintenance', to: '/monitors/maintenance' }
  // These leave no entry in the audit log.
  if (call.name === 'check_updates') return { key: 'chat.look.checked', to: '/containers' }
  if (call.name === 'scan_services') return { key: 'chat.look.scanned', to: '/settings/discovery' }
  if (call.name === 'propose_update_fix') return { key: 'chat.look.fix', to: page('/containers/runs/')(arg('runId')) }
  if (call.name === 'run_job') return { key: 'chat.look.run', to: job(arg('jobId')) }
  if (call.name === 'run_task') return { key: 'chat.look.run', to: task(arg('taskId')) }
  if (call.name === 'create_task' || call.name === 'delete_task') return { key: 'chat.look.tasks', to: '/automation/tasks' }
  if (arg('taskId')) return { key: 'chat.look.task', to: task(arg('taskId')) }
  if (arg('repoId')) return { key: 'chat.look.repo', to: page('/automation/backups/repos/')(arg('repoId')) }
  if (typeof call.args?.agentId === 'string') return { key: 'chat.look.agent', to: page('/automation/pilot/')(call.args.agentId) }
  // A deleted monitor has no page.
  const known = call.name.startsWith('delete_') || call.name.startsWith('undo_') ? undefined : BY_TARGET[kind]
  return known ? { key: known[0], to: known[1](id) } : { key: 'chat.look.audit', to: '/settings/audit' }
}

function split(target: string): [string, string] {
  const i = target.indexOf(':')
  return i < 0 ? [target, ''] : [target.slice(0, i), target.slice(i + 1)]
}
