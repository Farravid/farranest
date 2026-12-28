// Prints what each package and each file of src/ weighs in the web's JavaScript.
//   npm ci && node scripts/perf/bundle.mjs
import { gzipSync } from 'node:zlib'
import { build } from 'vite'

const sum = {}
await build({
  logLevel: 'warn',
  build: { write: false },
  plugins: [{
    name: 'weigh',
    generateBundle(_, bundle) {
      for (const c of Object.values(bundle)) {
        if (c.type !== 'chunk') continue
        console.log(`${c.fileName}: ${Math.round(c.code.length / 1024)} KiB, gzip ${Math.round(gzipSync(c.code, { level: 9 }).length / 1024)} KiB${c.isEntry ? ', entry' : ''}`)
        for (const [id, m] of Object.entries(c.modules)) {
          const lib = id.split('node_modules/').pop().split('/')
          const key = id.includes('node_modules/') ? lib.slice(0, lib[0][0] === '@' ? 2 : 1).join('/') : `src/${id.split('/src/').pop()}`
          const s = (sum[key] ??= { KiB: 0, gzipKiB: 0 })
          // Each module compressed on its own: a little over its share of the file.
          s.KiB += m.renderedLength / 1024
          s.gzipKiB += gzipSync(m.code ?? '', { level: 9 }).length / 1024
        }
      }
    },
  }],
})
console.log('\nBefore minifying:')
for (const [k, v] of Object.entries(sum).sort((a, b) => b[1].gzipKiB - a[1].gzipKiB).slice(0, 40)) {
  console.log(`${v.KiB.toFixed(0).padStart(7)} KiB ${v.gzipKiB.toFixed(0).padStart(6)} KiB gzip  ${k}`)
}
