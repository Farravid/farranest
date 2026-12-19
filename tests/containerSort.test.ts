import { test } from 'node:test'
import assert from 'node:assert/strict'
import { groupTotal, nextSort, sortGroups, sortRows } from '../src/lib/containerSort.ts'

const r = (name: string, cpu: number | null, mem: number | null, state = 'running') => ({ name, c: { state, cpuPct: cpu, memBytes: mem } })

test('sorts by cpu in both directions and keeps the order stable by name', () => {
  const rows = [r('b', 5, 1), r('a', 5, 2), r('c', 20, 3), r('d', 1, 4)]
  assert.deepEqual(sortRows(rows, { key: 'cpu', dir: 'desc' }).map((x) => x.name), ['c', 'a', 'b', 'd'])
  assert.deepEqual(sortRows(rows, { key: 'cpu', dir: 'asc' }).map((x) => x.name), ['d', 'a', 'b', 'c'])
})

test('sorts by memory', () => {
  const rows = [r('a', 0, 300), r('b', 0, 100), r('c', 0, 200)]
  assert.deepEqual(sortRows(rows, { key: 'mem', dir: 'desc' }).map((x) => x.name), ['a', 'c', 'b'])
})

test('stopped containers and missing figures go last, whichever the direction', () => {
  const rows = [r('stopped', 99, 99, 'exited'), r('none', null, null), r('low', 1, 1), r('high', 9, 9)]
  assert.deepEqual(sortRows(rows, { key: 'cpu', dir: 'desc' }).map((x) => x.name), ['high', 'low', 'none', 'stopped'])
  assert.deepEqual(sortRows(rows, { key: 'cpu', dir: 'asc' }).map((x) => x.name), ['low', 'high', 'none', 'stopped'])
})

test('sorts by name, and a row with no container does not break it', () => {
  const rows = [{ name: 'b' }, r('a', 1, 1)]
  assert.deepEqual(sortRows(rows, { key: 'name', dir: 'asc' }).map((x) => x.name), ['a', 'b'])
  assert.deepEqual(sortRows(rows, { key: 'name', dir: 'desc' }).map((x) => x.name), ['b', 'a'])
  assert.deepEqual(sortRows(rows, { key: 'cpu', dir: 'desc' }).map((x) => x.name), ['a', 'b'])
})

test('does not mutate its input', () => {
  const rows = [r('b', 1, 1), r('a', 2, 2)]
  sortRows(rows, { key: 'cpu', dir: 'desc' })
  assert.deepEqual(rows.map((x) => x.name), ['b', 'a'])
})

test('a stack totals its running containers and is null without figures', () => {
  assert.equal(groupTotal([r('a', 1.5, 10), r('b', 2, null), r('c', 50, 50, 'exited')], 'cpu'), 3.5)
  assert.equal(groupTotal([r('a', 1.5, 10), r('b', 2, null)], 'mem'), 10)
  assert.equal(groupTotal([r('c', 50, 50, 'exited'), { name: 'x' }], 'cpu'), null)
})

test('stacks are ranked by their total; by name they keep their order', () => {
  const groups = [{ id: 'small', rows: [r('a', 1, 1)] }, { id: 'idle', rows: [r('b', null, null)] }, { id: 'big', rows: [r('c', 4, 1), r('d', 4, 1)] }]
  assert.deepEqual(sortGroups(groups, { key: 'cpu', dir: 'desc' }).map((g) => g.id), ['big', 'small', 'idle'])
  assert.deepEqual(sortGroups(groups, { key: 'cpu', dir: 'asc' }).map((g) => g.id), ['small', 'big', 'idle'])
  assert.deepEqual(sortGroups(groups, { key: 'name', dir: 'desc' }).map((g) => g.id), ['small', 'idle', 'big'])
})

test('clicking a column picks a first direction, then flips it', () => {
  assert.deepEqual(nextSort({ key: 'name', dir: 'asc' }, 'cpu'), { key: 'cpu', dir: 'desc' })
  assert.deepEqual(nextSort({ key: 'cpu', dir: 'desc' }, 'cpu'), { key: 'cpu', dir: 'asc' })
  assert.deepEqual(nextSort({ key: 'cpu', dir: 'asc' }, 'name'), { key: 'name', dir: 'asc' })
})
