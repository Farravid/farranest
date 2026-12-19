import { ArrowLeft, BellOff, Eye, Info, Network as NetworkIcon, RefreshCw, Search, Trash2, Wifi } from 'lucide-react'
import { Fragment, useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { Device, DeviceTimeline, NetworkSettings, ScannerStatus } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Segmented, Skeleton, StatusDot, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { subnetOf } from '../lib/cidr'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'

export function deviceName(d: Device, t: (k: Key) => string) {
  return d.name || d.hostname || t('device.noName')
}

const mac = (m: string) => encodeURIComponent(m)

function ipCompare(a: string, b: string) {
  const pa = a.split('.').map(Number)
  const pb = b.split('.').map(Number)
  for (let i = 0; i < 4; i++) if (pa[i] !== pb[i]) return (pa[i] ?? 0) - (pb[i] ?? 0)
  return 0
}

function DeviceBadges({ d, inList }: { d: Device; inList?: boolean }) {
  const { t } = useI18n()
  return (
    <>
      {!d.known && !inList && <span className="badge badge--accent">{t('device.unknown')}</span>}
      {d.new && <span className="badge">{t('device.new')}</span>}
      {d.muted && (
        <span className="faint" role="img" title={t('device.mutedHint')} aria-label={t('device.mutedHint')}>
          <BellOff size={14} />
        </span>
      )}
      {d.watch && !d.muted && (
        <span className="faint" role="img" title={t('device.watchBadge')} aria-label={t('device.watchBadge')}>
          <Eye size={14} />
        </span>
      )}
    </>
  )
}

// ---------------- List ----------------

type Filter = 'all' | 'unknown' | 'new' | 'offline'

export function NetworkPage({ query }: { query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const q = useQuery<Device[]>('/devices')
  const scanner = useQuery<ScannerStatus>('/network/scanner')
  const [filter, setFilter] = useState<Filter>(() => {
    const f = query.get('f')
    return f === 'unknown' || f === 'new' || f === 'offline' ? f : 'all'
  })
  const [search, setSearch] = useState('')
  const [busy, setBusy] = useState(false)

  const counts = useMemo(() => {
    const c = { all: 0, unknown: 0, new: 0, offline: 0, online: 0 }
    for (const d of q.data ?? []) {
      c.all++
      if (!d.known) c.unknown++
      if (d.new) c.new++
      if (d.online) c.online++
      else c.offline++
    }
    return c
  }, [q.data])

  // Devices nobody has recognised get their own band on top; the rest go under the group the person gave them.
  const bands = useMemo(() => {
    const n = search.trim().toLowerCase()
    const shown = (q.data ?? [])
      .filter((d) => (filter === 'unknown' ? !d.known : filter === 'new' ? d.new : filter === 'offline' ? !d.online : true))
      .filter((d) => !n || [d.name, d.hostname, d.ip, d.mac, d.vendor, d.group].some((x) => x?.toLowerCase().includes(n)))
    const out = new Map<string, Device[]>()
    for (const d of shown) {
      const key = !d.known ? '\u0000unknown' : d.group || '\uffffother'
      out.set(key, [...(out.get(key) ?? []), d])
    }
    return [...out.entries()]
      .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
      .map(([key, list]) => ({
        key,
        label: key === '\u0000unknown' ? t('network.band.unknown') : key === '\uffffother' ? t('monitors.group.other') : key,
        list: list.sort((a, b) => Number(b.online) - Number(a.online) || ipCompare(a.ip, b.ip)),
      }))
  }, [q.data, filter, search, t])

  const scan = async () => {
    setBusy(true)
    try {
      await api.post('/network/scan')
      toast({ text: t('network.scanStarted') })
    } catch (err) {
      toast({ text: err instanceof ApiError && err.message !== err.code ? err.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const s = scanner.data
  const chips: [Filter, Key][] = [
    ['all', 'network.f.all'],
    ['unknown', 'network.f.unknown'],
    ['new', 'network.f.new'],
    ['offline', 'network.f.offline'],
  ]

  return (
    <div className="page">
      <PageHeader
        title={t('nav.network')}
        sub={
          q.data && q.data.length > 0 ? (
            <span className="figures">
              <span>{t('network.fig.devices', { n: counts.all })}</span>
              <span>{t('network.fig.online', { n: counts.online })}</span>
              {counts.unknown > 0 && <span data-tone="warn">{t('network.fig.unknown', { n: counts.unknown })}</span>}
              {s?.connected && s.lastScan && <span>{t('network.fig.sweep', { when: fmt.rel(s.lastScan.endedAt), subnets: s.subnets.join(', ') || '—' })}</span>}
            </span>
          ) : (
            t('network.sub')
          )
        }
        actions={
          isAdmin &&
          s?.connected && (
            <button className="btn" onClick={scan} disabled={busy} aria-busy={busy}>
              <RefreshCw /> {t('network.scanNow')}
            </button>
          )
        }
      />
      {s && (!s.connected || (s.lastScan && s.lastScan.errors.length > 0) || !s.lastScan) && (
        <div className="explain" data-status={s.connected ? 'degraded' : 'down'}>
          <Info />
          <div>
            <div>{s.connected ? (s.lastScan ? t('network.scanErrors') : t('network.firstScan')) : t('network.scannerOff')}</div>
            <div className="muted" style={{ fontSize: 'var(--text-sm)' }}>
              {s.connected ? s.lastScan?.errors.join(' · ') : t('network.scannerOffHelp')}
            </div>
          </div>
        </div>
      )}
      <div className="toolbar">
        <div className="filter-tabs" role="group" aria-label={t('uptime.filter')}>
          {chips.map(([f, key]) =>
            f !== 'all' && f !== filter && counts[f] === 0 ? null : (
              <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
                {t(key)} <span className="count">{q.data ? counts[f] : ''}</span>
              </button>
            ),
          )}
        </div>
        <div className="search-input">
          <Search />
          <input className="input" type="search" placeholder={t('network.search')} aria-label={t('network.search')} value={search} onChange={(e) => setSearch(e.target.value)} />
        </div>
      </div>
      {q.error ? (
        <ErrorState error={q.error} onRetry={q.reload} />
      ) : !q.data ? (
        <Skeleton h={320} r={10} />
      ) : q.data.length === 0 ? (
        <EmptyState icon={<NetworkIcon />} title={t('network.emptyTitle')} body={t('network.emptyBody')} />
      ) : bands.length === 0 ? (
        <EmptyState icon={<Search />} title={t('uptime.noMatchTitle')} body={t('uptime.noMatchBody')} />
      ) : (
        <div className="table-wrap">
          <table className="table table--compact net-table" aria-label={t('nav.network')}>
            <thead>
              <tr>
                <th>{t('network.col.device')}</th>
                <th className="hide-md">{t('device.vendor')}</th>
                <th>IP</th>
                <th className="hide-sm">MAC</th>
                <th data-align="end" className="hide-sm">
                  {t('network.col.seen')}
                </th>
              </tr>
            </thead>
            <tbody>
              {bands.map((b) => (
                <Fragment key={b.key}>
                  <tr className="table__group">
                    <td colSpan={5}>
                      {b.label} <span className="faint num">{b.list.length}</span>
                    </td>
                  </tr>
                  {b.list.map((d) => (
                    <tr key={d.mac}>
                      <td>
                        <span className="state-cell">
                          <StatusDot status={d.online ? 'up' : 'off'} />
                          <Link to={`/infrastructure/network/${mac(d.mac)}`} className="cell-name truncate">
                            {deviceName(d, t)}
                          </Link>
                          <DeviceBadges d={d} inList />
                        </span>
                      </td>
                      <td className="hide-md muted truncate cell-vendor">{d.vendor || '—'}</td>
                      <td className="mono cell-target">{d.ip}</td>
                      <td className="hide-sm mono cell-target">
                        {d.mac}
                        {d.random && (
                          <span className="badge" style={{ marginLeft: 6 }} title={t('device.randomHint')}>
                            {t('device.random')}
                          </span>
                        )}
                      </td>
                      <td className="num faint hide-sm">{d.online ? <span className="sr-only">{t('network.online')}</span> : fmt.rel(d.lastSeen)}</td>
                    </tr>
                  ))}
                </Fragment>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  )
}

// ---------------- Detail ----------------

export function DeviceDetail({ id }: { id: string }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  const { toast, confirm } = useFeedback()
  const q = useQuery<Device>(`/devices/${mac(id)}`)
  const all = useQuery<Device[]>('/devices')
  const netSet = useQuery<NetworkSettings>('/settings/network')
  const [form, setForm] = useState<{ name: string; group: string; notes: string; known: boolean; muted: boolean; watch: boolean } | null>(null)
  const [busy, setBusy] = useState(false)
  const d = q.data

  useEffect(() => {
    if (d) setForm({ name: d.name, group: d.group, notes: d.notes, known: d.known, muted: d.muted, watch: d.watch })
  }, [d])

  const groups = useMemo(() => [...new Set((all.data ?? []).map((x) => x.group).filter(Boolean))].sort(), [all.data])

  const back = (
    <Link to="/infrastructure/network" className="back-link">
      <ArrowLeft /> {t('nav.network')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!d || !form)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={240} h={28} />
        <div style={{ height: 20 }} />
        <Skeleton h={240} r={14} />
      </div>
    )

  const dirty = form.name !== d.name || form.group !== d.group || form.notes !== d.notes || form.known !== d.known || form.muted !== d.muted || form.watch !== d.watch
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    try {
      const next = await api.patch<Device>(`/devices/${mac(d.mac)}`, form)
      setQueryData(`/devices/${mac(d.mac)}`, next)
      invalidate('/devices')
      invalidate('/widgets/devices')
      invalidate('/review')
      toast({ text: t('device.saved', { name: deviceName(next, t) }), undo: { action: 'device.update', target: d.mac } })
    } catch (err) {
      toast({ text: err instanceof ApiError && err.message !== err.code ? err.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const markMine = async () => {
    setBusy(true)
    try {
      const next = await api.patch<Device>(`/devices/${mac(d.mac)}`, { ...form, known: true })
      setQueryData(`/devices/${mac(d.mac)}`, next)
      invalidate('/devices')
      invalidate('/widgets/devices')
      invalidate('/review')
      toast({ text: t('device.saved', { name: deviceName(next, t) }), undo: { action: 'device.update', target: d.mac } })
    } catch (err) {
      toast({ text: err instanceof ApiError && err.message !== err.code ? err.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const remove = async () => {
    const ok = await confirm({ title: t('device.deleteTitle', { name: deviceName(d, t) }), body: t('device.deleteBody'), action: t('device.delete'), danger: true })
    if (!ok) return
    try {
      const res = await api.del<{ approval?: { id: number } } | null>(`/devices/${mac(d.mac)}`)
      if (res && res.approval) {
        toast({ text: t('device.deletePending') })
        return
      }
      invalidate('/devices')
      invalidate('/widgets/devices')
      toast({ text: t('device.deleted', { name: deviceName(d, t) }) })
      navigate('/infrastructure/network')
    } catch (err) {
      toast({ text: err instanceof ApiError && err.message !== err.code ? err.message : t('error.generic.title'), tone: 'error' })
    }
  }

  const names: [string, string | undefined][] = [
    ['mDNS', d.names.mdns],
    ['NetBIOS', d.names.netbios],
    ['DNS', d.names.dns],
  ]

  return (
    <div className="page">
      <PageHeader
        back={back}
        title={deviceName(d, t)}
        sub={
          <span className="figures">
            <span className="state-cell" data-status={d.online ? 'up' : 'off'}>
              <StatusDot status={d.online ? 'up' : 'off'} />
              <span className="state-cell__word">{d.online ? t('network.onlineCap') : t('network.offlineSince', { when: fmt.rel(d.lastSeen) })}</span>
              <DeviceBadges d={d} />
            </span>
            <span className="mono">{d.ip}</span>
            {d.vendor && d.vendor !== deviceName(d, t) && <span>{d.vendor}</span>}
          </span>
        }
        actions={
          can('destructive') && (
            <button className="btn" onClick={remove}>
              <Trash2 /> {t('device.delete')}
            </button>
          )
        }
      />
      {!d.known && (
        <div className="explain" data-status="degraded">
          <Wifi />
          <div>
            <div>{t('device.unknownExplain', { when: fmt.dateTime(d.firstSeen) })}</div>
            <div className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              {t('device.unknownHelp')}
            </div>
            {isAdmin && (
              <button className="btn btn--sm" style={{ marginTop: 'var(--s-2)' }} onClick={markMine} disabled={busy} aria-busy={busy}>
                {t('device.mine')}
              </button>
            )}
          </div>
        </div>
      )}
      <div className="detail-grid">
        <div className="stack" style={{ minWidth: 0 }}>
          <Presence d={d} />
          <form className="panel" onSubmit={save}>
            <div className="panel__header">
              <h2 className="panel__title">{t('device.yours')}</h2>
            </div>
            <div className="panel__body form-grid" style={{ paddingTop: 0 }}>
              <Field label={t('form.name')} hint={d.hostname ? t('device.nameHint', { name: d.hostname }) : undefined}>
                {(fid, h) => <input id={fid} aria-describedby={h} className="input" disabled={!isAdmin} value={form.name} placeholder={d.hostname || d.vendor} onChange={(e) => setForm({ ...form, name: e.target.value })} />}
              </Field>
              <Field label={t('form.group')}>
                {(fid) => (
                  <>
                    <input id={fid} className="input" list="device-groups" disabled={!isAdmin} value={form.group} onChange={(e) => setForm({ ...form, group: e.target.value })} />
                    <datalist id="device-groups">
                      {groups.map((g) => (
                        <option key={g} value={g} />
                      ))}
                    </datalist>
                  </>
                )}
              </Field>
              <Field label={t('device.notes')} className="span-2">
                {(fid) => <textarea id={fid} className="textarea" disabled={!isAdmin} value={form.notes} onChange={(e) => setForm({ ...form, notes: e.target.value })} />}
              </Field>
            </div>
            {d.known && (
              <div className="setting-row">
                <div className="setting-row__text">
                  <strong>{t('device.knownLabel')}</strong>
                  <span>{t('device.knownHint')}</span>
                </div>
                <Switch checked={form.known} disabled={!isAdmin} onChange={(v) => setForm({ ...form, known: v })} label={t('device.knownLabel')} />
              </div>
            )}
            <div className="setting-row">
              <div className="setting-row__text">
                <strong>{t('device.mutedLabel')}</strong>
                <span>{t('device.mutedExplain')}</span>
              </div>
              <Switch checked={form.muted} disabled={!isAdmin} onChange={(v) => setForm({ ...form, muted: v })} label={t('device.mutedLabel')} />
            </div>
            {/* A random MAC changes when the phone forgets the Wi-Fi: watching it would report a departure that never happened. */}
            {d.known && !d.random && (
              <div className="setting-row">
                <div className="setting-row__text">
                  <strong>{t('device.watchLabel')}</strong>
                  <span>{t('device.watchHint', { n: netSet.data?.awayMinutes ?? 30 })}</span>
                </div>
                <Switch checked={form.watch} disabled={!isAdmin || form.muted} onChange={(v) => setForm({ ...form, watch: v })} label={t('device.watchLabel')} />
              </div>
            )}
            {isAdmin && (
              <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
                <button className={dirty ? 'btn btn--primary' : 'btn'} disabled={busy || !dirty} aria-busy={busy}>
                  {t('action.save')}
                </button>
              </div>
            )}
          </form>
          <section className="panel" aria-labelledby="ip-history">
            <div className="panel__header">
              <h2 className="panel__title" id="ip-history">
                {t('device.ipHistory')}
              </h2>
            </div>
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    <th>IP</th>
                    <th data-align="end">{t('device.firstSeen')}</th>
                    <th data-align="end">{t('device.lastSeen')}</th>
                  </tr>
                </thead>
                <tbody>
                  {[...d.ips]
                    .sort((a, b) => b.lastSeen.localeCompare(a.lastSeen))
                    .map((x) => (
                      <tr key={x.ip + x.firstSeen}>
                        <td className="mono">{x.ip}</td>
                        <td className="num">{fmt.dateTime(x.firstSeen)}</td>
                        <td className="num">{x.ip === d.ip && d.online ? t('network.online') : fmt.dateTime(x.lastSeen)}</td>
                      </tr>
                    ))}
                </tbody>
              </table>
            </div>
          </section>
        </div>
        <aside className="stack">
          <section className="panel" aria-labelledby="dev-facts">
            <div className="panel__header">
              <h2 className="panel__title" id="dev-facts">
                {t('device.facts')}
              </h2>
            </div>
            <div className="panel__body" style={{ paddingTop: 0 }}>
              <dl className="kv">
                <dt>MAC</dt>
                <dd className="mono">{d.mac}</dd>
                <dt>{t('device.vendor')}</dt>
                <dd>{d.vendor || (d.random ? t('device.random') : t('device.vendorUnknown'))}</dd>
                {names.filter(([, v]) => v).map(([k, v]) => (
                  <span key={k} style={{ display: 'contents' }}>
                    <dt>{k}</dt>
                    <dd className="mono">{v}</dd>
                  </span>
                ))}
                <dt>{t('device.firstSeen')}</dt>
                <dd className="num">{fmt.dateTime(d.firstSeen)}</dd>
                {!d.online && (
                  <>
                    <dt>{t('device.lastSeen')}</dt>
                    <dd className="num">{fmt.rel(d.lastSeen)}</dd>
                  </>
                )}
                <dt>{t('device.rtt')}</dt>
                <dd className="num">{d.rttMs == null ? '—' : `${fmt.num(d.rttMs)} ms`}</dd>
                <dt>{t('device.via')}</dt>
                <dd>{d.via.map((v) => t(`via.${v}` as Key)).join(', ') || '—'}</dd>
              </dl>
              {d.random && (
                <p className="faint" style={{ fontSize: 'var(--text-sm)', marginTop: 'var(--s-3)' }}>
                  {t('device.randomExplain')}
                </p>
              )}
            </div>
          </section>
        </aside>
      </div>
    </div>
  )
}

// ---------------- Presence ----------------

type Range = '1' | '7' | '30'

// The timeline of one device: a bar of present and away stretches over the
// range, then its changes, newest first.
function Presence({ d }: { d: Device }) {
  const { t, fmt } = useI18n()
  const [days, setDays] = useState<Range>('7')
  const q = useQuery<DeviceTimeline>(`/devices/${mac(d.mac)}/timeline?days=${days}`)
  const tl = q.data
  const stats = useMemo(() => {
    if (!tl) return null
    const span = new Date(tl.to).getTime() - new Date(tl.from).getTime()
    let present = 0
    let longest = 0
    let away = 0
    for (const p of tl.periods) {
      const ms = new Date(p.end).getTime() - new Date(p.start).getTime()
      if (p.state === 'present') present += ms
      else {
        away++
        longest = Math.max(longest, ms)
      }
    }
    return { span, pct: span > 0 ? (present / span) * 100 : 100, away, longest }
  }, [tl])
  // How long each return was away: the gap to the departure before it.
  const rows = useMemo(() => {
    if (!tl) return []
    return tl.events.slice(0, 15).map((e, i) => {
      let gone = 0
      if (e.kind === 'back') {
        const left = tl.events.slice(i + 1).find((x) => x.kind === 'away')
        if (left) gone = new Date(e.at).getTime() - new Date(left.at).getTime()
      }
      return { ...e, gone }
    })
  }, [tl])
  const span = stats?.span ?? 1
  const from = tl ? new Date(tl.from).getTime() : 0
  return (
    <section className="panel" aria-labelledby="dev-presence">
      <div className="panel__header presence__head">
        <h2 className="panel__title" id="dev-presence">
          {t('device.presence')}
        </h2>
        <Segmented<Range>
          value={days}
          onChange={setDays}
          label={t('device.presenceRange')}
          options={[
            { value: '1', label: t('range.24h') },
            { value: '7', label: t('range.7d') },
            { value: '30', label: t('range.30d') },
          ]}
        />
      </div>
      <div className="panel__body" style={{ paddingTop: 0 }}>
        {q.error ? (
          <ErrorState error={q.error} onRetry={q.reload} />
        ) : !tl || !stats ? (
          <Skeleton h={56} />
        ) : (
          <>
            <p className="figures presence__figures">
              <span>{t('device.presentPct', { pct: fmt.pct(stats.pct, 0) })}</span>
              <span>{stats.away === 0 ? t('device.neverAway') : t('device.absences', { n: stats.away })}</span>
              {stats.away > 0 && <span>{t('device.longest', { dur: fmt.dur(stats.longest) })}</span>}
            </p>
            <div className="presence" role="img" aria-label={t('device.presenceAria', { pct: fmt.pct(stats.pct, 0), n: stats.away })}>
              {tl.periods.map((p) => {
                const a = new Date(p.start).getTime()
                const b = new Date(p.end).getTime()
                const word = p.state === 'present' ? t('device.present') : t('device.away')
                return (
                  <span
                    key={p.start}
                    className="presence__span"
                    data-state={p.state}
                    style={{ left: `${((a - from) / span) * 100}%`, width: `${((b - a) / span) * 100}%` }}
                    title={`${word} · ${fmt.dur(b - a)} · ${fmt.dateTime(p.start)} – ${fmt.dateTime(p.end)}`}
                  />
                )
              })}
            </div>
            <div className="rstrip__ends faint num">
              <span>{fmt.dateTime(tl.from)}</span>
              <span>{t('device.now')}</span>
            </div>
            {rows.length > 0 && (
              <div className="table-wrap presence__changes">
                <table className="table table--compact">
                  <thead>
                    <tr>
                      <th>{t('device.change')}</th>
                      <th data-align="end">{t('device.when')}</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rows.map((e) => (
                      <tr key={e.at + e.kind}>
                        <td>
                          {e.kind === 'away' ? (
                            <span className="state-cell">
                              <StatusDot status="off" />
                              {t('device.evAway')}
                            </span>
                          ) : e.kind === 'back' ? (
                            <span className="state-cell">
                              <StatusDot status="up" />
                              {e.gone ? t('device.evBackAfter', { dur: fmt.dur(e.gone) }) : t('device.evBack')}
                            </span>
                          ) : (
                            <span>
                              {t('device.evIp')} <span className="mono">{e.ip}</span>
                              {e.prevIp && <span className="faint"> · {t('device.evIpWas', { ip: e.prevIp })}</span>}
                            </span>
                          )}
                        </td>
                        <td className="num">{fmt.dateTime(e.at)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </>
        )}
      </div>
    </section>
  )
}

// ---------------- Home widget ----------------

// ---------------- Settings ----------------

export function NetworkSettingsSection() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<NetworkSettings>('/settings/network')
  const scanner = useQuery<ScannerStatus>('/network/scanner')
  const [d, setD] = useState<(NetworkSettings & { subnetsText: string }) | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  useEffect(() => {
    if (q.data && !d) setD({ ...q.data, subnetsText: q.data.subnets.join('\n') })
  }, [q.data, d])
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!d)
    return (
      <div className="panel">
        <div className="panel__body stack">
          <Skeleton w="30%" />
          <Skeleton h={80} />
        </div>
      </div>
    )

  const save = async (e: FormEvent) => {
    e.preventDefault()
    const subnets = d.subnetsText
      .split(/[\n,]+/)
      .map((x) => x.trim())
      .filter(Boolean)
    const bad = subnets.find((s) => !/^\d{1,3}(\.\d{1,3}){3}\/\d{1,2}$/.test(s))
    if (bad) return setErr(t('netset.badSubnet', { s: bad }))
    if (d.interval < 60 || d.interval > 3600) return setErr(t('netset.badInterval'))
    setErr('')
    setBusy(true)
    try {
      const body: NetworkSettings = { subnets, interval: d.interval, dnsServer: d.dnsServer, alertUnknown: d.alertUnknown, alertRandom: d.alertRandom, awayMinutes: d.awayMinutes }
      const next = await api.put<NetworkSettings>('/settings/network', body)
      setQueryData('/settings/network', next)
      setD({ ...next, subnetsText: next.subnets.join('\n') })
      invalidate('/network/scanner')
      toast({ text: t('settings.saved'), undo: { action: 'settings.network', target: 'network' } })
    } catch (er) {
      toast({ text: er instanceof ApiError && er.message !== er.code ? er.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const detected = scanner.data?.interfaces ?? []
  return (
    <section className="section">
      <h2>{t('settings.network')}</h2>
      <p>{t('netset.intro')}</p>
      <form className="panel" onSubmit={save} noValidate>
        <div className="panel__body form-grid">
          <Field
            label={t('netset.subnets')}
            className="span-2"
            error={err || undefined}
            hint={
              detected.length
                ? t('netset.subnetsAuto', { list: detected.map((i) => `${i.cidr} (${i.name})`).join(', ') })
                : t('netset.subnetsHint')
            }
          >
            {(fid, h) => (
              <textarea id={fid} aria-describedby={h} className="textarea mono" rows={3} placeholder={detected.map((i) => subnetOf(i.cidr)).join('\n') || '192.0.2.0/24'} value={d.subnetsText} onChange={(e) => setD({ ...d, subnetsText: e.target.value })} />
            )}
          </Field>
          <Field label={t('netset.interval')} hint={t('unit.secondsHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={60} max={3600} className="input num" value={d.interval} onChange={(e) => setD({ ...d, interval: Number(e.target.value) })} />}
          </Field>
          <Field label={t('netset.dns')} hint={t('netset.dnsHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" placeholder="192.0.2.1" value={d.dnsServer} onChange={(e) => setD({ ...d, dnsServer: e.target.value })} />}
          </Field>
        </div>
        <div className="setting-row">
          <div className="setting-row__text">
            <strong>{t('netset.alertUnknown')}</strong>
            <span>{t('netset.alertUnknownHint')}</span>
          </div>
          <Switch checked={d.alertUnknown} onChange={(v) => setD({ ...d, alertUnknown: v })} label={t('netset.alertUnknown')} />
        </div>
        <div className="setting-row">
          <div className="setting-row__text">
            <strong>{t('netset.alertRandom')}</strong>
            <span>{t('netset.alertRandomHint')}</span>
          </div>
          <Switch checked={d.alertRandom} disabled={!d.alertUnknown} onChange={(v) => setD({ ...d, alertRandom: v })} label={t('netset.alertRandom')} />
        </div>
        <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
          <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
            {t('action.save')}
          </button>
        </div>
      </form>
    </section>
  )
}
