import { ArrowLeft, BellOff, Network as NetworkIcon, Radar, RefreshCw, Search, Trash2, Wifi } from 'lucide-react'
import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { Device, DevicesWidget, NetworkSettings, ScannerStatus } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Skeleton, StatusDot, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'

type Filter = 'all' | 'unknown' | 'new' | 'online' | 'random'

export function deviceName(d: Device, t: (k: Key) => string) {
  return d.name || d.hostname || d.vendor || t('device.noName')
}

const mac = (m: string) => encodeURIComponent(m)

function ipCompare(a: string, b: string) {
  const pa = a.split('.').map(Number)
  const pb = b.split('.').map(Number)
  for (let i = 0; i < 4; i++) if (pa[i] !== pb[i]) return (pa[i] ?? 0) - (pb[i] ?? 0)
  return 0
}

function DeviceBadges({ d }: { d: Device }) {
  const { t } = useI18n()
  return (
    <>
      {!d.known && <span className="badge badge--accent">{t('device.unknown')}</span>}
      {d.new && <span className="badge">{t('device.new')}</span>}
      {d.muted && (
        <span className="faint" title={t('device.mutedHint')} aria-label={t('device.mutedHint')}>
          <BellOff size={14} />
        </span>
      )}
    </>
  )
}

// ---------------- Scanner banner ----------------

function ScannerBanner() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const q = useQuery<ScannerStatus>('/network/scanner')
  const [busy, setBusy] = useState(false)
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!q.data) return <Skeleton h={64} r={10} />
  const s = q.data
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
  return (
    <div className="explain" data-status={s.connected ? 'up' : 'down'} style={{ alignItems: 'center', flexWrap: 'wrap' }}>
      <StatusDot status={s.connected ? 'up' : 'down'} />
      <div style={{ flex: 1, minWidth: 220 }}>
        <div style={{ fontWeight: 500 }}>{s.connected ? t('network.scannerOk') : t('network.scannerOff')}</div>
        <div className="faint" style={{ fontSize: 'var(--text-sm)' }}>
          {s.connected && s.lastScan
            ? t('network.lastScan', { when: fmt.rel(s.lastScan.endedAt), n: s.lastScan.devices, subnets: s.subnets.join(', ') || '—' })
            : s.connected
              ? t('network.firstScan')
              : t('network.scannerOffHelp')}
        </div>
        {s.lastScan && s.lastScan.errors.length > 0 && (
          <div style={{ fontSize: 'var(--text-sm)', color: 'var(--warn)' }}>{s.lastScan.errors.join(' · ')}</div>
        )}
      </div>
      {isAdmin && s.connected && (
        <button className="btn btn--sm" onClick={scan} disabled={busy} aria-busy={busy}>
          <RefreshCw /> {t('network.scanNow')}
        </button>
      )}
    </div>
  )
}

// ---------------- List ----------------

export function NetworkPage({ query }: { query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const q = useQuery<Device[]>('/devices')
  const [filter, setFilter] = useState<Filter>((query.get('f') as Filter) || 'all')
  const [search, setSearch] = useState('')

  const counts = useMemo(() => {
    const c = { all: 0, unknown: 0, new: 0, online: 0, random: 0 }
    for (const d of q.data ?? []) {
      c.all++
      if (!d.known) c.unknown++
      if (d.new) c.new++
      if (d.online) c.online++
      if (d.random) c.random++
    }
    return c
  }, [q.data])

  const shown = useMemo(() => {
    const n = search.trim().toLowerCase()
    return (q.data ?? [])
      .filter((d) => {
        if (filter === 'unknown') return !d.known
        if (filter === 'new') return d.new
        if (filter === 'online') return d.online
        if (filter === 'random') return d.random
        return true
      })
      .filter((d) => !n || [d.name, d.hostname, d.ip, d.mac, d.vendor, d.group].some((x) => x?.toLowerCase().includes(n)))
      .sort((a, b) => Number(a.known) - Number(b.known) || Number(b.online) - Number(a.online) || ipCompare(a.ip, b.ip))
  }, [q.data, filter, search])

  const tabs: [Filter, Key][] = [
    ['all', 'network.f.all'],
    ['unknown', 'network.f.unknown'],
    ['new', 'network.f.new'],
    ['online', 'network.f.online'],
    ['random', 'network.f.random'],
  ]

  return (
    <div className="page">
      <PageHeader title={t('nav.network')} sub={t('network.sub')} />
      <div style={{ marginBottom: 'var(--s-4)' }}>
        <ScannerBanner />
      </div>
      <div className="toolbar">
        <div className="filter-tabs" role="group" aria-label={t('uptime.filter')}>
          {tabs.map(([f, key]) => (
            <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
              {t(key)} <span className="count">{q.data ? counts[f] : ''}</span>
            </button>
          ))}
        </div>
        <div className="search-input">
          <Search />
          <input className="input" type="search" placeholder={t('network.search')} aria-label={t('network.search')} value={search} onChange={(e) => setSearch(e.target.value)} />
        </div>
      </div>
      {q.error ? (
        <ErrorState error={q.error} onRetry={q.reload} />
      ) : !q.data ? (
        <div className="list" aria-busy="true">
          {Array.from({ length: 8 }, (_, i) => (
            <div className="drow" key={i}>
              <Skeleton w={8} h={8} r={8} />
              <div className="stack" style={{ gap: 6 }}>
                <Skeleton w={`${30 + ((i * 13) % 40)}%`} />
                <Skeleton w="40%" h={10} />
              </div>
              <Skeleton h={12} />
              <Skeleton h={12} />
              <Skeleton h={12} />
            </div>
          ))}
        </div>
      ) : q.data.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<NetworkIcon />} title={t('network.emptyTitle')} body={t('network.emptyBody')} />
        </div>
      ) : shown.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<Search />} title={t('uptime.noMatchTitle')} body={t('uptime.noMatchBody')} />
        </div>
      ) : (
        <div className="list" role="table" aria-label={t('nav.network')}>
          <div className="list__head drow" role="row" style={{ minHeight: 0 }}>
            <span />
            <span role="columnheader">{t('network.col.device')}</span>
            <span role="columnheader">IP</span>
            <span role="columnheader" className="col-mac">
              MAC
            </span>
            <span role="columnheader" className="col-seen" style={{ textAlign: 'right' }}>
              {t('network.col.seen')}
            </span>
          </div>
          {shown.map((d) => (
            <div className="drow" role="row" key={d.mac} data-unknown={!d.known || undefined}>
              <span role="cell">
                <StatusDot status={d.online ? 'up' : 'off'} />
              </span>
              <div role="cell" style={{ minWidth: 0 }}>
                <div className="row" style={{ gap: 6, minWidth: 0, flexWrap: 'wrap' }}>
                  <Link to={`/network/${mac(d.mac)}`} className="mrow__name truncate" style={{ maxWidth: '100%' }}>
                    {deviceName(d, t)}
                  </Link>
                  <DeviceBadges d={d} />
                </div>
                <div className="mrow__meta truncate">
                  {[d.vendor || (d.random ? t('device.randomVendor') : t('device.vendorUnknown')), d.group].filter(Boolean).join(' · ')}
                </div>
              </div>
              <span role="cell" className="mono num drow__ip">
                {d.ip}
              </span>
              <span role="cell" className="mono faint col-mac" style={{ fontSize: 'var(--text-sm)' }}>
                {d.mac}
                {d.random && (
                  <span className="badge" style={{ marginLeft: 6 }} title={t('device.randomHint')}>
                    {t('device.random')}
                  </span>
                )}
              </span>
              <span role="cell" className="faint num col-seen" style={{ textAlign: 'right', fontSize: 'var(--text-sm)' }}>
                {d.online ? t('network.online') : fmt.rel(d.lastSeen)}
              </span>
            </div>
          ))}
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
  const [form, setForm] = useState<{ name: string; group: string; notes: string; known: boolean; muted: boolean } | null>(null)
  const [busy, setBusy] = useState(false)
  const d = q.data

  useEffect(() => {
    if (d) setForm({ name: d.name, group: d.group, notes: d.notes, known: d.known, muted: d.muted })
  }, [d])

  const groups = useMemo(() => [...new Set((all.data ?? []).map((x) => x.group).filter(Boolean))].sort(), [all.data])

  const back = (
    <Link to="/network" className="back-link">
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

  const dirty = form.name !== d.name || form.group !== d.group || form.notes !== d.notes || form.known !== d.known || form.muted !== d.muted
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
      navigate('/network')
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
    <div className="page" style={{ maxWidth: 1080 }}>
      <PageHeader
        back={back}
        title={deviceName(d, t)}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <span className="badge" data-status={d.online ? 'up' : 'off'}>
              <span className="dot" data-status={d.online ? 'up' : 'off'} aria-hidden="true" />
              {d.online ? t('network.online') : t('network.offline')}
            </span>
            <DeviceBadges d={d} />
            <span className="mono faint num">{d.ip}</span>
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
            <div>{t('device.unknownExplain', { when: fmt.rel(d.firstSeen) })}</div>
            <div className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              {t('device.unknownHelp')}
            </div>
          </div>
        </div>
      )}
      <div className="detail-grid">
        <div className="stack" style={{ minWidth: 0 }}>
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
            <div className="setting-row">
              <div className="setting-row__text">
                <strong>{t('device.knownLabel')}</strong>
                <span>{t('device.knownHint')}</span>
              </div>
              <Switch checked={form.known} disabled={!isAdmin} onChange={(v) => setForm({ ...form, known: v })} label={t('device.knownLabel')} />
            </div>
            <div className="setting-row">
              <div className="setting-row__text">
                <strong>{t('device.mutedLabel')}</strong>
                <span>{t('device.mutedExplain')}</span>
              </div>
              <Switch checked={form.muted} disabled={!isAdmin} onChange={(v) => setForm({ ...form, muted: v })} label={t('device.mutedLabel')} />
            </div>
            {isAdmin && (
              <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
                <button className="btn btn--primary" disabled={busy || !dirty} aria-busy={busy}>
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
                    <th>{t('device.firstSeen')}</th>
                    <th>{t('device.lastSeen')}</th>
                  </tr>
                </thead>
                <tbody>
                  {[...d.ips]
                    .sort((a, b) => b.lastSeen.localeCompare(a.lastSeen))
                    .map((x) => (
                      <tr key={x.ip + x.firstSeen}>
                        <td className="mono num">{x.ip}</td>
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
                <dd>{d.vendor || (d.random ? t('device.randomVendor') : t('device.vendorUnknown'))}</dd>
                {names.map(([k, v]) => (
                  <span key={k} style={{ display: 'contents' }}>
                    <dt>{k}</dt>
                    <dd className="mono">{v || '—'}</dd>
                  </span>
                ))}
                <dt>{t('device.firstSeen')}</dt>
                <dd className="num">{fmt.dateTime(d.firstSeen)}</dd>
                <dt>{t('device.lastSeen')}</dt>
                <dd className="num">{d.online ? t('network.online') : fmt.rel(d.lastSeen)}</dd>
                <dt>{t('device.rtt')}</dt>
                <dd className="num">{d.rttMs == null ? '—' : `${d.rttMs.toFixed(1)} ms`}</dd>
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

// ---------------- Home widget ----------------

export function NetworkWidget() {
  const { t, fmt } = useI18n()
  const { data, error, reload } = useQuery<DevicesWidget>('/widgets/devices', 60000)
  return (
    <section className="panel" aria-labelledby="w-network">
      <div className="panel__header">
        <h2 className="panel__title" id="w-network">
          <Link to="/network">{t('nav.network')}</Link>
        </h2>
      </div>
      <div className="panel__body">
        {error ? (
          <ErrorState error={error} onRetry={reload} />
        ) : !data ? (
          <div className="stat-grid">
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} h={52} r={10} />
            ))}
          </div>
        ) : data.total === 0 ? (
          <p className="muted">{t('network.widgetEmpty')}</p>
        ) : (
          <>
            <div className="stat-grid" style={{ gridTemplateColumns: 'repeat(2, 1fr)' }}>
              <Link to="/network?f=online" className="stat">
                <span className="stat__label">
                  <StatusDot status="up" /> {t('network.f.online')}
                </span>
                <span className="stat__value">
                  {data.online}
                  <span className="faint" style={{ fontSize: 'var(--text-sm)', fontWeight: 400 }}>
                    {' '}
                    / {data.total}
                  </span>
                </span>
              </Link>
              <Link to="/network?f=unknown" className="stat">
                <span className="stat__label">
                  <Radar size={12} /> {t('network.f.unknown')}
                </span>
                <span className="stat__value">{data.unknown}</span>
              </Link>
            </div>
            {data.new.length > 0 && (
              <div style={{ marginTop: 'var(--s-3)' }}>
                <div className="faint" style={{ fontSize: 'var(--text-xs)', marginBottom: 4 }}>
                  {t('network.newDevices')}
                </div>
                {data.new.slice(0, 5).map((d) => (
                  <Link key={d.mac} to={`/network/${mac(d.mac)}`} className="widget-device">
                    <StatusDot status={d.online ? 'up' : 'off'} />
                    <span className="truncate" style={{ flex: 1 }}>
                      {deviceName(d, t)}
                      {!d.known && <span className="badge badge--accent" style={{ marginLeft: 6 }}>{t('device.unknown')}</span>}
                    </span>
                    <span className="faint num" style={{ fontSize: 'var(--text-xs)' }}>
                      {fmt.rel(d.firstSeen)}
                    </span>
                  </Link>
                ))}
              </div>
            )}
          </>
        )}
      </div>
    </section>
  )
}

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
      const body: NetworkSettings = { subnets, interval: d.interval, dnsServer: d.dnsServer, alertUnknown: d.alertUnknown, alertRandom: d.alertRandom }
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
              <textarea id={fid} aria-describedby={h} className="textarea mono" rows={3} placeholder={detected.map((i) => i.cidr).join('\n') || '192.168.1.0/24'} value={d.subnetsText} onChange={(e) => setD({ ...d, subnetsText: e.target.value })} />
            )}
          </Field>
          <Field label={t('netset.interval')} hint={t('unit.secondsHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={60} max={3600} className="input num" value={d.interval} onChange={(e) => setD({ ...d, interval: Number(e.target.value) })} />}
          </Field>
          <Field label={t('netset.dns')} hint={t('netset.dnsHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" placeholder="192.168.1.1" value={d.dnsServer} onChange={(e) => setD({ ...d, dnsServer: e.target.value })} />}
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
