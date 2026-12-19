import { test } from 'node:test'
import assert from 'node:assert/strict'
import { nestingErrors } from './check-css-nesting.mjs'

test('flat rules and rules inside container at-rules pass', () => {
  const css = `
/* a { b { } } */
.a { color: red; content: "{"; }
@media (max-width: 639px) { .a { color: blue } @supports (display: grid) { .b { display: grid } } }
@keyframes spin { from { opacity: 0 } to { opacity: 1 } }
@font-face { font-family: X; src: url(x.woff2); }
@layer base { .c { margin: 0 } }`
  assert.deepEqual(nestingErrors(css), [])
})

test('a missing brace is caught at the rule that stays open', () => {
  const css = `.gpu-block .figure-row {
  margin: 0;

.ctr-table td { padding: 0 }
`
  const errs = nestingErrors(css)
  assert.equal(errs[0].parent, '.gpu-block .figure-row')
  assert.equal(errs[0].parentLine, 1)
  assert.equal(errs[0].selector, '.ctr-table td')
  assert.ok(errs.at(-1).unclosed)
})

test('anything nested in a style rule fails', () => {
  assert.equal(nestingErrors('.a { &:hover { color: red } }').length, 1)
  assert.equal(nestingErrors('.a { @media (min-width: 1px) { color: red } }').length, 1)
})
