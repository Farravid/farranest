// Leaves a .gz next to each text file of dist/, for the hub to serve without compressing it on every request.
import { readdirSync, readFileSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { gzipSync } from 'node:zlib'

for (const f of readdirSync('dist', { recursive: true })) {
  if (!/\.(js|css|html|svg|json|webmanifest)$/.test(f)) continue
  const raw = readFileSync(join('dist', f))
  const gz = gzipSync(raw, { level: 9 })
  if (gz.length < raw.length) writeFileSync(join('dist', `${f}.gz`), gz)
}
