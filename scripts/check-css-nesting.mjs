// Fails when a style rule sits inside another style rule. The stylesheets never
// nest on purpose, and native CSS nesting makes a missing `}` valid CSS: the
// build passes while every rule after it stops matching (that happened once in
// app.css). Only these at-rules may contain rules.
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'

const containers = new Set(['media', 'supports', 'layer', 'container', 'keyframes', 'font-feature-values'])

export function nestingErrors(css) {
  const errors = []
  const stack = [] // per open block: { kind: 'at' | 'rule', name, line }
  let prelude = ''
  let preludeLine = 1
  let line = 1
  for (let i = 0; i < css.length; i++) {
    const c = css[i]
    if (c === '\n') line++
    if (c === '/' && css[i + 1] === '*') {
      const end = css.indexOf('*/', i + 2)
      const stop = end < 0 ? css.length : end + 2
      for (let j = i; j < stop; j++) if (css[j] === '\n') line++
      i = stop - 1
      continue
    }
    if (c === '"' || c === "'") {
      let j = i + 1
      while (j < css.length && css[j] !== c) j += css[j] === '\\' ? 2 : 1
      prelude += css.slice(i, j + 1)
      i = j
      continue
    }
    if (c === '{') {
      const head = prelude.trim()
      const at = /^@([\w-]+)/.exec(head)
      const parent = stack[stack.length - 1]
      if (parent && (parent.kind === 'rule' || !containers.has(parent.name))) {
        errors.push({ line: preludeLine, selector: head, parent: parent.head, parentLine: parent.line })
      }
      stack.push({ kind: at ? 'at' : 'rule', name: at?.[1], head, line: preludeLine })
      prelude = ''
      continue
    }
    if (c === '}') {
      stack.pop()
      prelude = ''
      continue
    }
    if (c === ';') {
      prelude = ''
      continue
    }
    if (!prelude.trim()) preludeLine = line
    prelude += c
  }
  if (stack.length) errors.push({ line, selector: '(end of file)', parent: stack[stack.length - 1].head, parentLine: stack[stack.length - 1].line, unclosed: true })
  return errors
}

if (import.meta.url === `file://${process.argv[1]}`) {
  const dir = process.argv[2] ?? 'src/styles'
  let failed = false
  for (const f of readdirSync(dir).filter((f) => f.endsWith('.css'))) {
    const seen = new Set()
    for (const e of nestingErrors(readFileSync(join(dir, f), 'utf8'))) {
      failed = true
      if (seen.has(e.parentLine)) continue
      seen.add(e.parentLine)
      const what = e.unclosed ? 'is never closed' : `contains «${e.selector}» (line ${e.line})`
      console.error(`${join(dir, f)}:${e.parentLine}: «${e.parent}» ${what}; a } is probably missing`)
    }
  }
  process.exit(failed ? 1 : 0)
}
