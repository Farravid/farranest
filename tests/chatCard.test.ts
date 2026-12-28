import { test } from 'node:test'
import assert from 'node:assert/strict'
import { cardArgs, endTitle, howItEnded, keepsRefusing, longOutput, stoppable, whatToLookAt } from '../src/lib/chatCard.ts'
import { en } from '../src/i18n/en.ts'
import { es } from '../src/i18n/es.ts'

const action = (names: Record<string, string>) => ({ id: 1, description: '', tainted: false, decidedAt: null, result: null, names })

test('a card shows the name of a thing instead of its id', () => {
  const args = cardArgs({ name: 'mute_incident', args: { incident: 12, action: 'silence', minutes: 60, idempotencyKey: 'x' }, action: action({ incident: 'Cámara (12)' }) }) // spanish:ok a name with an accent
  assert.deepEqual(
    args.map((a) => [a.arg, a.text]),
    [
      ['incident', 'Cámara (12)'], // spanish:ok a name with an accent
      ['action', 'silence'],
      ['minutes', '60'],
    ],
  )
  assert.equal(args[1].key, 'chat.val.action.silence')
})

test('what it acts on goes first and the incident last, whatever order they come in', () => {
  const args = cardArgs({ name: 'edit_monitor', args: { incidentId: 3, interval: 60, monitorId: 4 }, action: action({ incidentId: 'Paperless (3)', monitorId: 'Prowlarr' }) })
  assert.deepEqual(args.map((a) => a.arg), ['monitorId', 'interval', 'incidentId'])
})

test('without a name the id stays, and a script keeps its lines', () => {
  const args = cardArgs({ name: 'set_task_script', args: { taskId: 3, script: '# one\nrm x', enabled: false }, action: action({}) })
  assert.deepEqual(args.map((a) => a.text), ['3', '# one\nrm x', 'false'])
  assert.deepEqual(args.map((a) => a.block), [false, true, false])
  assert.equal(args[2].key, 'chat.val.no')
})

test('the change of a file shows only which one: the diff has the rest', () => {
  const args = cardArgs({ name: 'edit_app_config', args: { container: '1:a', path: '/x', old: 'a', new: 'b', version: 'v' }, action: null })
  assert.deepEqual(args.map((a) => a.arg), ['container', 'path'])
})

test('a change that was cut says what to look at, and where', () => {
  const look = (name: string, targets: string[], args: Record<string, unknown> = {}) => whatToLookAt({ name, args, targets })
  const cases: [ReturnType<typeof look>, string, string][] = [
    [look('restart_container', ['container:1:grafana']), 'container', '/containers/1%3Agrafana'],
    [look('apply_update', ['container:1:grafana']), 'update', '/containers/1%3Agrafana/update'],
    [look('edit_app_config', ['container:1:grafana']), 'file', '/containers/1%3Agrafana'],
    [look('restart_unit', ['unit:2:smbd.service']), 'unit', '/infrastructure/machines/2'],
    [look('set_thresholds', ['machine:2']), 'machine', '/infrastructure/machines/2'],
    [look('open_maintenance', ['monitor:4']), 'maintenance', '/monitors/maintenance'],
    [look('edit_monitor', ['monitor:4']), 'monitor', '/monitors/4'],
    [look('delete_monitor', ['monitor:4']), 'audit', '/settings/audit'],
    [look('undo_change', ['monitor:4']), 'audit', '/settings/audit'],
    [look('mute_incident', ['incident:4']), 'incident', '/monitors/incidents'],
    [look('mark_device_known', ['device:aa:bb:cc:dd:ee:ff']), 'device', '/infrastructure/network/aa%3Abb%3Acc%3Add%3Aee%3Aff'],
    [look('refresh_repo', ['repo:2'], { repoId: 2 }), 'repo', '/automation/backups/repos/2'],
    [look('check_repo', ['tool:check_repo'], { repoId: 2 }), 'repo', '/automation/backups/repos/2'],
    [look('run_job', ['tool:run_job'], { jobId: 9 }), 'run', '/automation/tasks/9'],
    // /automation/tasks/9 is the job 9, which runs another task.
    [look('run_task', ['tool:run_task'], { taskId: 9 }), 'run', '/automation/tasks/9/edit'],
    ...['set_task_script', 'set_backup_plan', 'update_task', 'restore_task_version'].map(
      (n): [ReturnType<typeof look>, string, string] => [look(n, [`tool:${n}`], { taskId: 9 }), 'task', '/automation/tasks/9/edit'],
    ),
    [look('check_updates', ['tool:check_updates']), 'checked', '/containers'],
    [look('scan_services', ['tool:scan_services']), 'scanned', '/settings/discovery'],
    [look('propose_update_fix', ['container:1:grafana'], { runId: 7 }), 'fix', '/containers/runs/7'],
    [look('create_task', ['tool:create_task']), 'tasks', '/automation/tasks'],
    [look('propose_agent_change', ['tool:propose_agent_change'], { agentId: 'updates' }), 'agent', '/automation/pilot/updates'],
    [look('docker_prune', ['tool:docker_prune'], { machineId: 1 }), 'audit', '/settings/audit'],
  ]
  for (const [got, key, to] of cases) {
    assert.deepEqual(got, { key: `chat.look.${key}`, to })
    assert.ok(got.key in en && got.key in es, got.key)
  }
})

test('the actions an agent may do alone are told one by one', () => {
  const [a] = cardArgs({ name: 'propose_agent_change', args: { actions: 'runbooks.on_alert, updates.revert' }, action: action({}) })
  assert.deepEqual(a.list, [{ key: 'pilot.action.runbooks.on_alert', text: 'runbooks.on_alert' }, { key: 'pilot.action.updates.revert', text: 'updates.revert' }])
  for (const x of a.list ?? []) assert.ok(x.key in en, x.key)
})

test('a command is told by its own block, not among the arguments', () => {
  assert.deepEqual(cardArgs({ name: 'run_command', args: { machineId: 1, command: 'true\u202e', why: 'to test' }, action: action({ machineId: 'atlas' }) }), [])
})

test('a command can be stopped from its card only while it runs', () => {
  const at = (state: 'running' | 'pending' | 'confirmed', name = 'run_command') => stoppable({ name, args: { machineId: 7 }, state })
  assert.equal(at('running'), 7)
  assert.equal(at('pending'), null)
  assert.equal(at('confirmed'), null)
  assert.equal(at('running', 'restart_unit'), null)
})

test('the card of a command says why it ended', () => {
  const said = (state: string, exitCode: number | null) => howItEnded({ state, exitCode, seconds: 7 })
  assert.equal(en[said('stopped', null).key as 'cmd.end.stopped'], 'A person stopped it after {seconds} s')
  assert.equal(said('timeout', null).key, 'cmd.end.timeout')
  assert.equal(said('unknown', null).key, 'cmd.end.unknown')
  assert.deepEqual(said('done', 3), { key: 'cmd.end.done', vars: { seconds: 7, code: 3 }, ok: false })
  assert.equal(said('done', 0).ok, true)
  assert.equal(said('stopped', 0).ok, false)
})

test('a command that never ran is not told as ended', () => {
  assert.equal(en[endTitle(undefined)], 'The command did not run')
  assert.equal(en[endTitle({ state: 'done', exitCode: 1, seconds: 2, output: null, dropped: 0 })], 'The command ended')
})

test('a long output starts folded', () => {
  assert.equal(longOutput('one\ntwo'), false)
  assert.equal(longOutput('line\n'.repeat(20)), true)
  assert.equal(longOutput('x'.repeat(900)), true)
})

test('trying again is not offered where the machine does not allow commands', () => {
  assert.equal(keepsRefusing('commands_off'), true)
  assert.equal(keepsRefusing('busy'), false)
})
