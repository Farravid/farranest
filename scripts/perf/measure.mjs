// Measures what Farranest spends on a large simulated house and prints a
// Markdown table. See README.md. Needs podman, Go and Node 24 on Linux.
//
//   node scripts/perf/measure.mjs [--no-build] [--out table.md]
//   node scripts/perf/measure.mjs --profile <dir> [--no-build]
//   node scripts/perf/measure.mjs --quick      # does the script work?
//   node scripts/perf/measure.mjs --compare a.json b.json
import { execFileSync, spawnSync } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { gzipSync } from 'node:zlib'

const root = path.resolve(import.meta.dirname, '../..')
const PORT = 18080
const CDP = 18222
const HUB = `http://127.0.0.1:${PORT}`
const P = 'farranest-perf'

// The ten the web calls most: --profile counts them over a visit to each main
// page and five minutes on Home.
const ROUTES = [
  '/services', '/monitors', '/uptime/summary', '/backups', '/machines',
  '/ignored', '/containers', '/incidents', '/review', '/map/summary',
]
const PAGES = ['/', '/uptime', '/machines', '/network', '/updates', '/backups', '/infrastructure/map']

const args = process.argv.slice(2)
const flag = (n) => args.includes(n)
const value = (n) => (flag(n) ? args[args.indexOf(n) + 1] : undefined)

// --quick only tells whether the script itself works.
const REST = flag('--quick') ? 20e3 : 5 * 60e3
const MINUTE = flag('--quick') ? 5e3 : 60e3
const SETTLE = flag('--quick') ? 20e3 : 180e3

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const log = (...a) => console.error(new Date().toISOString().slice(11, 19), ...a)
const podman = (...a) => execFileSync('podman', a, { encoding: 'utf8', maxBuffer: 1 << 28, stdio: ['ignore', 'pipe', 'inherit'] }).trim()
const quiet = (...a) => spawnSync('podman', a, { stdio: 'ignore' })
const sorted = (v) => [...v].sort((a, b) => a - b)
const at = (v, q) => sorted(v)[Math.min(v.length - 1, Math.floor(q * v.length))]
const median = (v) => at(v, 0.5)
const mean = (v) => v.reduce((a, b) => a + b, 0) / v.length
const MB = 1 << 20

async function until(what, fn, ms = 120e3, every = 250) {
  for (const end = Date.now() + ms; Date.now() < end; await sleep(every)) {
    const v = await fn()
    if (v) return v
  }
  throw new Error(`gave up waiting for ${what}`)
}

const work = mkdtempSync(path.join(tmpdir(), `${P}-`))
chmodSync(work, 0o755) // the containers run as another user

function cleanup() {
  quiet('rm', '-f', '-t', '5', ...['hub', 'agents', 'archify', 'chrome'].map((n) => `${P}-${n}`))
  quiet('volume', 'rm', '-f', `${P}-data`, `${P}-sock`, `${P}-keys`)
  rmSync(work, { recursive: true, force: true })
}

// --- containers

const HOME = ['--network', 'host', '--read-only', '--cap-drop', 'ALL', '--security-opt', 'no-new-privileges']

const hubArgs = [
  ...HOME, '--tmpfs', '/tmp:size=64m', '--memory', '1g',
  '-v', `${P}-data:/data`, '-v', `${P}-sock:/run/farranest-archify`,
  '-e', 'FARRANEST_DEMO=1', '-e', 'FARRANEST_COOKIE_SECURE=false',
  // Without one the demo takes a new key each start, and the machines stop trusting it.
  '-e', `FARRANEST_SECRET_KEY=${randomBytes(32).toString('base64')}`,
  '-e', `FARRANEST_ADDR=127.0.0.1:${PORT}`, '-e', `FARRANEST_STATUS_ADDR=127.0.0.1:${PORT + 1}`,
]

const up = async () => {
  try {
    return (await fetch(`${HUB}/api/v1/healthz`)).ok
  } catch {
    return false
  }
}

async function startHub(extra = []) {
  podman('run', '-d', '--name', `${P}-hub`, ...hubArgs, ...extra, `localhost/${P}-hub`)
  await until('the hub', up)
}

async function startAgents() {
  podman('run', '-d', '--name', `${P}-agents`, ...HOME, '-v', `${P}-keys:/data`, '-v', `${work}/house:/house:ro`,
    '--entrypoint', '/house', `localhost/${P}-hub`, 'agents', HUB, '/data')
  await until('the five machines', () => {
    const r = spawnSync('podman', ['logs', `${P}-agents`], { encoding: 'utf8' })
    return (r.stdout + r.stderr).split(': connected').length > 5
  }, 60e3)
}

function cgroup(name) {
  const pid = podman('inspect', '-f', '{{.State.Pid}}', `${P}-${name}`)
  const dir = '/sys/fs/cgroup' + readFileSync(`/proc/${pid}/cgroup`, 'utf8').trim().split('::')[1]
  const stat = (f) => Object.fromEntries(readFileSync(`${dir}/${f}`, 'utf8').trim().split('\n').map((l) => l.split(' ')).map(([k, v]) => [k, +v]))
  return {
    cpu: () => stat('cpu.stat').usage_usec,
    // What `docker stats` shows: everything but the page cache it can drop.
    mem() {
      const s = stat('memory.stat')
      const total = +readFileSync(`${dir}/memory.current`, 'utf8')
      return { used: total - s.inactive_file, anon: s.anon, total }
    },
  }
}

// --- the machine must be quiet

function busy() {
  const f = readFileSync('/proc/stat', 'utf8').split('\n')[0].trim().split(/\s+/).slice(1, 9).map(Number)
  return (f.reduce((a, b) => a + b, 0) - f[3] - f[4]) * 1e4 // ticks of 10 ms, in microseconds
}

// The most CPU others may use while something is measured, in cores.
const NOISE = 2

async function whenQuiet() {
  let said = false
  await until('a quiet machine', async () => {
    const b = busy()
    await sleep(5000)
    const cores = (busy() - b) / 5e6
    if (cores > NOISE && !said) log(`waiting: the machine is using ${cores.toFixed(1)} cores`), (said = true)
    return cores <= NOISE
  }, 3600e3, 100)
}

// Runs fn again while something else was using the CPU. `own` are our
// containers; fn returns as "spent" what one it started has used.
async function clean(what, fn, own, noise = NOISE) {
  for (let i = 0; i < 6; i++) {
    await whenQuiet()
    log(what)
    const t = Date.now(), b = busy(), mine = own.map((c) => c.cpu())
    const out = await fn()
    const others = (busy() - b - own.reduce((s, c, k) => s + c.cpu() - mine[k], out.spent ?? 0)) / ((Date.now() - t) * 1e3)
    if (others <= noise) return out
    log(`  again: others used ${others.toFixed(1)} cores`)
  }
  throw new Error(`${what}: the machine is never quiet`)
}

async function rest(cg, ms = REST) {
  const c0 = cg.cpu(), t0 = performance.now(), used = [], anon = []
  while (performance.now() - t0 < ms) {
    await sleep(5000)
    const m = cg.mem()
    used.push(m.used / MB)
    anon.push(m.anon / MB)
  }
  return { cpu: (cg.cpu() - c0) / 1e3 / (performance.now() - t0) * 100, used: mean(used), anon: mean(anon) }
}

// --- API

async function login() {
  const r = await fetch(`${HUB}/api/v1/auth/login`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username: 'admin', password: 'farranest-demo' }),
  })
  if (!r.ok) throw new Error(`login: ${r.status}`)
  const cookie = r.headers.getSetCookie()[0].split(';')[0]
  return { cookie, csrf: (await r.json()).csrf }
}

const call = async (s, method, route, body) => {
  const r = await fetch(`${HUB}/api/v1${route}`, {
    method, headers: { Cookie: s.cookie, 'X-Farranest-CSRF': s.csrf, 'Content-Type': 'application/json' },
    body: body && JSON.stringify(body),
  })
  const text = await r.text()
  if (!r.ok) throw new Error(`${method} ${route}: ${r.status} ${text.slice(0, 200)}`)
  return text
}

async function latencies(s) {
  const out = {}
  for (const route of ROUTES) {
    const ms = []
    let bytes = 0
    for (let i = 0; i < 220; i++) {
      const t = performance.now()
      bytes = (await call(s, 'GET', route)).length
      if (i >= 20) ms.push(performance.now() - t)
    }
    out[route] = { median: median(ms), p95: at(ms, 0.95), kb: bytes / 1024 }
  }
  return out
}

// --- browser

// Without the back-forward cache off, each page left behind keeps its event
// stream, and the sixth finds Chromium's six connections to the hub taken.
async function browser(s) {
  podman('run', '-d', '--name', `${P}-chrome`, '--network', 'host', '--user', '65532', '--shm-size', '256m',
    '--tmpfs', '/tmp:mode=1777', '-e', 'HOME=/tmp', '--entrypoint', '/usr/bin/chromium', `localhost/${P}-archify`,
    '--headless=new', '--no-sandbox', '--disable-gpu', '--disable-background-networking', '--no-first-run', '--disable-features=BackForwardCache',
    '--user-data-dir=/tmp/profile', `--remote-debugging-port=${CDP}`, '--window-size=1440,900', 'about:blank')
  const pages = await until('Chromium', () => fetch(`http://127.0.0.1:${CDP}/json/list`).then((r) => r.json()).catch(() => null))
  const ws = new WebSocket(pages.find((p) => p.type === 'page').webSocketDebuggerUrl)
  await new Promise((ok, no) => ((ws.onopen = ok), (ws.onerror = no)))
  let id = 0
  const pending = new Map(), handlers = new Map()
  ws.onmessage = ({ data }) => {
    const m = JSON.parse(data)
    if (m.id) {
      const [ok, no] = pending.get(m.id)
      pending.delete(m.id)
      m.error ? no(new Error(m.error.message)) : ok(m.result)
    } else {
      const handle = handlers.get(m.method)
      if (typeof handle === 'function') handle(m.params)
    }
  }
  const send = (method, params = {}) => new Promise((ok, no) => {
    pending.set(++id, [ok, no])
    ws.send(JSON.stringify({ id, method, params }))
  })
  await send('Network.enable')
  await send('Page.enable')
  const [name, ...rest] = s.cookie.split('=')
  await send('Network.setCookie', { name, value: rest.join('='), url: HUB, httpOnly: true })
  const evaluate = async (expression) => (await send('Runtime.evaluate', { expression, returnByValue: true })).result.value
  return { send, handlers, evaluate, close: () => quiet('rm', '-f', '-t', '0', `${P}-chrome`) }
}

// Home is on screen when the first service of the demo is.
const SEEN = `new MutationObserver((_, o) => {
  if (!document.body?.innerText.includes('Vaultwarden')) return
  o.disconnect()
  requestAnimationFrame(() => setTimeout(() => { window.__seen = performance.now() }))
}).observe(document, { childList: true, subtree: true, characterData: true })`

async function firstScreen(b) {
  await b.send('Page.addScriptToEvaluateOnNewDocument', { source: SEEN })
  await b.send('Network.setCacheDisabled', { cacheDisabled: true })
  await b.send('Network.setBypassServiceWorker', { bypass: true }) // a first visit has none
  const ms = [], js = []
  for (let i = 0; i < (flag('--quick') ? 3 : 21); i++) {
    const scripts = new Set()
    let bytes = 0
    b.handlers.set('Network.responseReceived', (p) => p.type === 'Script' && scripts.add(p.requestId))
    b.handlers.set('Network.loadingFinished', (p) => { if (scripts.has(p.requestId)) bytes += p.encodedDataLength })
    await b.send('Page.navigate', { url: `${HUB}/` })
    await sleep(300) // the old document's __seen goes with it
    ms.push(await until('Home', () => b.evaluate('window.__seen'), 30e3, 100).catch(async (e) => {
      throw new Error(`${e.message}; on screen: ${await b.evaluate('document.body?.innerText.slice(0, 1500)')}`)
    }))
    js.push(bytes / 1024)
    await b.send('Page.navigate', { url: 'about:blank' })
    await sleep(700)
  }
  b.handlers.clear()
  await b.send('Network.setCacheDisabled', { cacheDisabled: false })
  await b.send('Network.setBypassServiceWorker', { bypass: false })
  return { ms: median(ms.slice(1)), jsKB: median(js) }
}

// --- the house

async function build() {
  // podman 5.4 does not know symbolic modes in COPY --chmod.
  const file = `${work}/Dockerfile`
  writeFileSync(file, readFileSync(path.join(root, 'Dockerfile'), 'utf8').replace('--chmod=a=rX', '--chmod=0755'))
  for (const target of ['hub', 'archify', 'web']) {
    log(`building ${target}`)
    podman('build', '--quiet', '-f', file, '--target', target, '-t', `localhost/${P}-${target}`, root)
  }
}

const go = (...a) => execFileSync('go', a, { cwd: root, env: { ...process.env, CGO_ENABLED: '0' }, stdio: ['ignore', 'inherit', 'inherit'] })

async function house() {
  cleanup()
  mkdirSync(work, { recursive: true, mode: 0o755 })
  go('build', '-o', `${work}/house`, './scripts/perf/house')
  podman('volume', 'create', '--opt', 'type=tmpfs', '--opt', 'device=tmpfs', '--opt', 'o=uid=65532,gid=65532', `${P}-sock`)
  log('building the house')
  await startHub()
  await startAgents()
  podman('rm', '-f', '-t', '0', `${P}-agents`)
  podman('stop', `${P}-hub`)
  podman('run', '--rm', '-v', `${P}-data:/data`, '-v', `${work}/house:/house:ro`, '--entrypoint', '/house', `localhost/${P}-hub`, 'grow', '/data/farranest.db')
}

async function size(s) {
  const n = async (r) => JSON.parse(await call(s, 'GET', r)).length
  return { machines: await n('/machines'), containers: await n('/containers'), monitors: await n('/monitors') }
}

async function starts() {
  const ms = []
  for (let i = 0; i < (flag('--quick') ? 2 : 11); i++) {
    podman('start', `${P}-hub`)
    await until('the hub', up, 60e3, 5)
    ms.push(Date.now() - Date.parse(podman('inspect', '-f', '{{.State.StartedAt.Format "2006-01-02T15:04:05.000Z07:00"}}', `${P}-hub`)))
    await sleep(1000)
    podman('stop', `${P}-hub`)
  }
  return median(ms)
}

function weights() {
  const files = podman('run', '--rm', `localhost/${P}-web`, 'sh', '-c', 'cd /src/dist && find . -name "*.js" -type f').split('\n')
  let raw = 0, gz = 0
  for (const f of files) {
    const b = execFileSync('podman', ['run', '--rm', `localhost/${P}-web`, 'cat', `/src/dist/${f}`], { maxBuffer: 1 << 28 })
    raw += b.length
    gz += gzipSync(b, { level: 9 }).length
  }
  const image = (n) => +podman('image', 'inspect', '-f', '{{.Size}}', `localhost/${P}-${n}`) / 1e6
  return { jsRawKB: raw / 1024, jsGzipKB: gz / 1024, hubMB: image('hub'), archifyMB: image('archify') }
}

async function drawing(s) {
  // The hub draws as soon as it sees archify: held still, archify is at rest.
  podman('rm', '-f', '-i', '-t', '0', `${P}-archify`)
  podman('pause', `${P}-hub`)
  podman('run', '-d', '--name', `${P}-archify`, '--network', 'none', '--read-only', '--cap-drop', 'ALL', '--security-opt', 'no-new-privileges',
    '--tmpfs', '/tmp:size=512m,mode=1777', '--memory', '1g', '-v', `${P}-sock:/run/farranest-archify`, `localhost/${P}-archify`)
  const cg = cgroup('archify')
  const map = async () => JSON.parse(await call(s, 'GET', '/map'))
  await sleep(10_000)
  const before = cg.mem()
  podman('unpause', `${P}-hub`)
  await until('archify', async () => (await map()).renderer.available)
  const idle = () => until('the map', async () => { const m = await map(); return !m.running && m }, 900e3, 500)
  await sleep(15_000)
  await idle()
  let peak = 0, anon = 0
  const watch = setInterval(() => {
    const m = cg.mem()
    peak = Math.max(peak, m.used / MB)
    anon = Math.max(anon, m.anon / MB)
  }, 50)
  const c0 = cg.cpu(), t0 = performance.now()
  await call(s, 'POST', '/map/regenerate', { scope: 'all' })
  await sleep(1000)
  const m = await idle()
  const seconds = (performance.now() - t0) / 1e3, cpu = (cg.cpu() - c0) / 1e6
  clearInterval(watch)
  await sleep(MINUTE)
  const after = cg.mem()
  return {
    diagrams: m.diagrams.length, failed: m.failed, before: before.used / MB, peak, anon, seconds, cpu,
    spent: cg.cpu(), after: after.used / MB, afterAnon: after.anon / MB, afterTotal: after.total / MB,
  }
}

async function measure() {
  if (!flag('--no-build')) await build()
  await house()
  const r = { weights: weights() }
  podman('rm', `${P}-hub`)
  podman('create', '--name', `${P}-hub`, ...hubArgs, `localhost/${P}-hub`)
  // The hub that starts and podman itself count as others here.
  r.start = await clean('start-up', starts, [], NOISE + 2)
  podman('start', `${P}-hub`)
  await until('the hub', up)
  await startAgents()
  let s = await login()
  r.house = await size(s)
  const hub = cgroup('hub')
  log('settling', JSON.stringify(r.house))
  await sleep(SETTLE)
  let b = await browser(s)
  r.screen = await clean('first screen', () => firstScreen(b), [hub, cgroup('chrome')])
  b.close()
  await sleep(MINUTE)
  r.closed = await clean('at rest, web closed', () => rest(hub), [hub])
  b = await browser(s)
  await b.send('Page.navigate', { url: `${HUB}/` })
  await sleep(MINUTE)
  r.open = await clean('at rest, Home open', () => rest(hub), [hub, cgroup('chrome')])
  b.close()
  r.api = await clean('API', () => latencies(s), [hub])
  r.map = await clean('map', () => drawing(s), [hub])
  return r
}

// --- profile

async function profile(dir) {
  mkdirSync(dir, { recursive: true })
  if (!flag('--no-build')) await build()
  await house()
  const store = path.join(root, 'internal/store/store.go')
  const src = readFileSync(store, 'utf8')
  const traced = src.replace('sql.Open("sqlite", dsn)', 'sql.Open("sqlite-traced", dsn)')
  if (traced === src) throw new Error('store.go no longer opens the database as expected')
  writeFileSync(`${work}/store.go`, traced)
  writeFileSync(`${work}/overlay.json`, JSON.stringify({ Replace: {
    [store]: `${work}/store.go`,
    [path.join(root, 'internal/store/perftrace.go')]: path.join(import.meta.dirname, 'trace.go.txt'),
  } }))
  // The interface comes from the image's build, for go:embed.
  rmSync(path.join(root, 'dist'), { recursive: true, force: true })
  podman('create', '--name', `${P}-dist`, `localhost/${P}-web`)
  podman('cp', `${P}-dist:/src/dist`, path.join(root, 'dist'))
  podman('rm', `${P}-dist`)
  go('build', '-overlay', `${work}/overlay.json`, '-o', `${work}/farranest`, './cmd/farranest')
  podman('rm', `${P}-hub`)
  await startHub(['-v', `${work}/farranest:/usr/local/bin/farranest:ro`])
  const save = async (file, route) => writeFileSync(path.join(dir, file), Buffer.from(await (await fetch(`http://127.0.0.1:6060${route}`)).arrayBuffer()))
  const minutes = async (name) => {
    await save(`queries-warm.json`, '/queries?reset=1')
    await save(`cpu-${name}.pprof`, `/debug/pprof/profile?seconds=${REST / 1e3}`)
    await save(`queries-${name}.json`, '/queries')
    await save(`heap-${name}.pprof`, '/debug/pprof/heap?gc=1')
    await save(`allocs-${name}.pprof`, '/debug/pprof/allocs')
    await save(`runtime-${name}.txt`, '/debug/pprof/heap?debug=1') // what Go holds and the peak of the process
  }
  await startAgents()
  await sleep(SETTLE)
  log('profiling, web closed')
  await minutes('closed')
  const s = await login()
  const b = await browser(s)
  const calls = {}
  b.handlers.set('Network.requestWillBeSent', ({ request }) => {
    const u = new URL(request.url)
    if (!u.pathname.startsWith('/api/v1/')) return
    const k = `${request.method} ${u.pathname.slice(7)}`
    calls[k] = (calls[k] ?? 0) + 1
  })
  for (const p of PAGES) {
    await b.send('Page.navigate', { url: `${HUB}${p}` })
    await sleep(10e3)
  }
  await b.send('Page.navigate', { url: `${HUB}/` })
  log('profiling, Home open')
  await minutes('open')
  const shot = await b.send('Page.captureScreenshot', { format: 'png' })
  writeFileSync(path.join(dir, 'home.png'), Buffer.from(shot.data, 'base64'))
  writeFileSync(path.join(dir, 'calls.json'), JSON.stringify(Object.entries(calls).sort((x, y) => y[1] - x[1]), null, 1))
  for (const route of ROUTES) {
    await fetch('http://127.0.0.1:6060/queries?reset=1')
    await call(s, 'GET', route)
    await save(`queries-api${route.replaceAll('/', '-')}.json`, '/queries')
  }
  podman('stop', `${P}-hub`)
  podman('cp', `${P}-hub:/data/farranest.db`, path.join(dir, 'farranest.db')) // for EXPLAIN QUERY PLAN
}

// --- table

function rows(r) {
  const out = [
    ['CPU at rest, web closed (% of a core)', r.closed.cpu, 2],
    ['Memory at rest, web closed (MiB)', r.closed.used, 0],
    ['of which the process (MiB)', r.closed.anon, 0],
    ['CPU at rest, Home open (% of a core)', r.open.cpu, 2],
    ['Memory at rest, Home open (MiB)', r.open.used, 0],
    ['of which the process, Home open (MiB)', r.open.anon, 0],
    ['Start until it answers (ms)', r.start, 0],
    ['Image, farranest (MB)', r.weights.hubMB, 1],
    ['Image, farranest-archify (MB)', r.weights.archifyMB, 1],
    ['JavaScript, all (KiB)', r.weights.jsRawKB, 0],
    ['JavaScript, all, gzip (KiB)', r.weights.jsGzipKB, 0],
    ['JavaScript the first screen downloads (KiB, as sent)', r.screen.jsKB, 0],
    ['Time to the first screen (ms)', r.screen.ms, 0],
  ]
  for (const [k, v] of Object.entries(r.api)) out.push([`GET ${k}, median (ms)`, v.median, 2], [`GET ${k}, p95 (ms)`, v.p95, 2])
  out.push(
    ['Memory of archify, just started (MiB)', r.map.before, 0],
    ['Memory of archify, drawing, peak (MiB)', r.map.peak, 0],
    ['Memory of archify, 1 min after drawing (MiB)', r.map.after, 0],
    ['of which processes (MiB)', r.map.afterAnon, 0],
    ['with all the page cache (MiB)', r.map.afterTotal, 0],
    [`CPU to draw the map, ${r.map.diagrams} diagrams (s)`, r.map.cpu, 1],
  )
  return out
}

const table = (r) => [
  `House: ${r.house.machines} machines, ${r.house.containers} containers, ${r.house.monitors} monitors.`, '',
  '| Measure | Value |', '| --- | ---: |', ...rows(r).map(([n, v, d]) => `| ${n} | ${v.toFixed(d)} |`), '',
].join('\n')

function compare(a, b) {
  const y = rows(b)
  return ['| Measure | First | Second | Difference |', '| --- | ---: | ---: | ---: |', ...rows(a).map(([n, v, d], i) => {
    const w = y[i][1], pct = v === w ? 0 : (Math.abs(v - w) / Math.min(v, w)) * 100
    return `| ${n} | ${v.toFixed(d)} | ${w.toFixed(d)} | ${pct.toFixed(1)} %${pct >= 10 ? ' **(over 10 %)**' : ''} |`
  }), ''].join('\n')
}

if (flag('--compare')) {
  const [a, b] = args.slice(args.indexOf('--compare') + 1).map((f) => JSON.parse(readFileSync(f)))
  console.log(compare(a, b))
  rmSync(work, { recursive: true })
} else {
  for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => (cleanup(), process.exit(1)))
  try {
    if (flag('--profile')) await profile(path.resolve(value('--profile')))
    else {
      const r = await measure()
      const out = value('--out')
      if (out) {
        writeFileSync(out, table(r))
        writeFileSync(out.replace(/\.md$/, '') + '.json', JSON.stringify(r, null, 1))
      }
      console.log(table(r))
    }
  } catch (e) {
    for (const n of ['hub', 'agents', 'archify']) {
      const r = spawnSync('podman', ['logs', '--tail', '15', `${P}-${n}`], { encoding: 'utf8' })
      if (r.status === 0) log(`${n}:\n${r.stdout}${r.stderr}`)
    }
    throw e
  } finally {
    cleanup()
  }
}
