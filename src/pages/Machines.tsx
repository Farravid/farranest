import { AlertTriangle, ArrowLeft, ArrowUpCircle, Check, Copy, HardDrive, Info, MoreHorizontal, Pause, Play, Plus, RotateCw, ScrollText, Search, Server, Square, X } from 'lucide-react'
import { Fragment, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { act, api, ApiError, stream } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { Container, Enrollment, Gpu, Incident, Machine, MetricSeries, Power, ProxmoxGuest, ProxmoxView, Range, SmartDisk, SmartView, Status, Threshold, Unit, UpdateItem } from '../api/types'
import { SeriesChart } from '../components/charts'
import { DiagnoseButton } from '../components/Diagnose'
import { useCopy, useFeedback } from '../components/feedback'
import { HandsOffButton, HandsOffNote } from '../components/HandsOff'
import { EmptyState, ErrorState, LiveDot, Menu, PageHeader, Rich, Segmented, Skeleton, StatusBadge, StatusDot, Switch } from '../components/ui'
import { useI18n, type Key, type T } from '../i18n'
import { plainRich } from '../lib/rich'
import { Link, navigate } from '../lib/router'
import { useReadOnly, useSession } from '../session'
import { useStateLine } from './Updates'
import { Ambiguous, Missing } from './SettingsProxmox'

const pct = (v: number | null | undefined) => (v == null ? '—' : `${Math.round(v)} %`)

export function Meter({ label, value, detail }: { label: string; value: number | null; detail?: string }) {
  const { t } = useI18n()
  const level = value == null ? undefined : value >= 90 ? 'critical' : value >= 80 ? 'high' : undefined
  return (
    <div className="meter">
      <div className="row" style={{ justifyContent: 'space-between' }}>
        <span>{label}</span>
        <span className="num" style={{ color: 'var(--text-2)' }} title={detail}>
          {value == null ? t('machine.noReading') : pct(value)}
        </span>
      </div>
      <div
        className="meter__bar"
        role="meter"
        aria-label={label}
        aria-valuenow={value == null ? undefined : Math.round(value)}
        aria-valuemin={0}
        aria-valuemax={100}
      >
        {value != null && <div className="meter__fill" data-level={level} style={{ width: `${Math.min(100, value)}%` }} />}
      </div>
    </div>
  )
}

export function machineLine(m: Machine, t: (k: Key, v?: Record<string, string | number>) => string, since: (s: string) => string) {
  if (m.status === 'off') return t('machine.offFor', { d: since(m.statusSince) })
  if (m.status === 'pending') return t('machine.pendingLine')
  if (m.status === 'down') return t('machine.downFor', { d: since(m.statusSince) })
  return m.osVersion
}

// ---------------- List ----------------

/** Open incidents that belong to a machine: its own check, and thresholds and disks, which the server names «<machine> · …». */
export function machineIncidents(m: Machine, incidents: Incident[] | undefined) {
  return (incidents ?? []).filter((i) => !i.endedAt && i.suppressedBy == null && (i.monitorId === m.monitorId || i.monitorName.startsWith(`${m.name} · `)))
}

function busiestDisk(m: Machine) {
  return m.disks.reduce<Machine['disks'][number] | undefined>((a, d) => (d.pct > (a?.pct ?? -1) ? d : a), undefined)
}

/** A percentage with its 4 px meter, coloured by the machine's thresholds; without a reading, only «—». */
function PctMeter({ value, label, level }: { value: number | null | undefined; label: string; level?: string }) {
  if (value == null) return <span className="faint">—</span>
  return (
    <span className="pct-meter">
      <span className="num">{pct(value)}</span>
      <Bar value={value} level={level} label={label} />
    </span>
  )
}

export function Machines() {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { data, error, reload } = useQuery<Machine[]>('/machines')
  const incidents = useQuery<Incident[]>('/incidents')
  const pve = useQuery<ProxmoxView>('/proxmox')
  const [enrolling, setEnrolling] = useState(false)
  const list = useMemo(() => {
    const order: Record<string, number> = {
      down: 0,
      degraded: 1,
      pending: 2,
      up: 3,
      off: 4,
    }
    return [...(data ?? [])].sort((a, b) => order[a.status] - order[b.status] || Number(b.local) - Number(a.local) || a.name.localeCompare(b.name))
  }, [data])
  const count = (s: Machine['status']) => list.filter((m) => m.status === s).length
  const alerts = list.reduce((n, m) => n + machineIncidents(m, incidents.data).length, 0)

  return (
    <div className="page">
      <PageHeader
        title={t('nav.machines')}
        sub={
          data && data.length > 0 ? (
            <span className="figures">
              <span>{t('machines.fig.count', { n: data.length })}</span>
              {count('up') + count('degraded') > 0 && <span>{t('machines.fig.on', { n: count('up') + count('degraded') })}</span>}
              {count('off') > 0 && <span>{t('machines.fig.off', { n: count('off') })}</span>}
              {count('down') > 0 && <span data-tone="down">{t('machines.fig.down', { n: count('down') })}</span>}
              {count('pending') > 0 && <span>{t('machines.fig.pending', { n: count('pending') })}</span>}
              {alerts > 0 && <span data-tone="down">{t('monitors.fig.attention', { n: alerts })}</span>}
            </span>
          ) : (
            t('machines.sub')
          )
        }
        actions={
          isAdmin && (
            <button className="btn btn--primary" onClick={() => setEnrolling(true)}>
              <Plus /> {t('machines.add')}
            </button>
          )
        }
      />
      {count('pending') >= pendingLimit && (
        <div className="explain" data-status="degraded" role="status">
          <Info />
          <div>
            <strong>{t('machines.queueFull', { n: pendingLimit })}</strong>
            <div>{t('machines.queueFullBody')}</div>
          </div>
        </div>
      )}
      {error ? (
        <ErrorState error={error} onRetry={reload} />
      ) : !data ? (
        <Skeleton h={160} r={10} />
      ) : list.length === 0 ? (
        <EmptyState
          icon={<Server />}
          title={t('machines.emptyTitle')}
          body={t('machines.emptyBody')}
          action={
            isAdmin && (
              <button className="btn btn--primary" onClick={() => setEnrolling(true)}>
                <Plus /> {t('machines.add')}
              </button>
            )
          }
        />
      ) : (
        <div className="table-wrap">
          <table className="table machine-table" aria-label={t('nav.machines')}>
            <thead>
              <tr>
                <th>{t('monitors.col.state')}</th>
                <th>{t('monitors.col.name')}</th>
                <th className="hide-lg">{t('machines.col.system')}</th>
                <th className="hide-sm">CPU</th>
                <th className="hide-md">RAM</th>
                <th className="hide-sm">{t('machines.col.disk')}</th>
                <th className="hide-xl">GPU</th>
                <th data-align="end" className="hide-md">
                  {t('machine.uptime')}
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((m) => (
                <MachineRow key={m.id} m={m} open={machineIncidents(m, incidents.data)} guest={pve.data?.guests?.find((g) => g.machineId === m.id)} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {pve.data && pve.data.state !== 'off' && <ProxmoxInventory v={pve.data} />}
      {enrolling && <EnrollDialog onClose={() => setEnrolling(false)} />}
    </div>
  )
}

/** As many as Farranest keeps waiting (maxPending in internal/fleet/conn.go). */
const pendingLimit = 20

/** Approve or reject a machine that showed up without an enrolment token. */
function useDecide(m: Machine, after?: (approved: boolean) => void) {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  return async (ok: boolean) => {
    if (ok) {
      const yes = await confirm({
        title: t('machines.approveTitle', { name: m.name }),
        body: t('machines.approveBody', { fp: m.fingerprint }),
        action: t('machines.approve'),
      })
      if (!yes) return
    }
    try {
      await api.post(`/machines/${m.id}/${ok ? 'approve' : 'reject'}`, { fingerprint: m.fingerprint })
    } catch (e) {
      const changed = e instanceof ApiError && e.code === 'machine_changed'
      toast({ text: changed ? t('machines.changed', { name: m.name }) : t('error.generic.title'), tone: 'error' })
      invalidate('/machines')
      invalidate('/review')
      return
    }
    invalidate('/machines')
    invalidate('/review')
    toast({
      text: ok ? t('machines.approved', { name: m.name }) : t('machines.rejected', { name: m.name }),
    })
    after?.(ok)
  }
}

function MachineRow({ m, open, guest }: { m: Machine; open: Incident[]; guest?: ProxmoxGuest }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const live = m.status === 'up' || m.status === 'degraded'
  const disk = busiestDisk(m)
  const decide = useDecide(m)
  const reason =
    m.status === 'off'
      ? m.power === 'intermittent'
        ? ''
        : t('machine.offAlert')
      : m.status === 'pending'
        ? t('machines.pendingMeta', {
            os: m.osVersion,
            when: fmt.rel(m.statusSince),
          })
        : open.length === 1
          ? open[0].message
          : open.length > 1
            ? t('machine.alertsN', { n: open.length, list: open.map((i) => (i.monitorName.startsWith(`${m.name} · `) ? i.monitorName.slice(m.name.length + 3) : i.monitorName)).join(', ') })
            : ''
  return (
    <tr data-status={m.status}>
      <td style={{ width: '1%' }}>
        <span className="state-cell" data-status={m.status === 'pending' ? 'unknown' : m.status}>
          <LiveDot status={m.status as Status} />
          <span className="state-cell__word">
            {t(`status.${m.status}` as Key)}
            {m.status !== 'up' && m.status !== 'pending' && ` · ${fmt.since(m.statusSince)}`}
          </span>
        </span>
      </td>
      <td className="mon-table__name">
        <span className="row" style={{ gap: 'var(--s-2)', flexWrap: 'wrap', rowGap: 4 }}>
          {m.status === 'pending' ? (
            <span className="cell-name">{m.name}</span>
          ) : (
            <Link to={`/infrastructure/machines/${m.id}`} className="cell-name">
              {m.name}
            </Link>
          )}
          {m.local && <span className="badge">{t('machine.thisHost')}</span>}
          {guest && <LinkedGuest g={guest} />}
        </span>
        {reason && (
          <span className="cell-reason" data-status={open.length ? open[0].status : undefined}>
            {reason}
          </span>
        )}
        {m.sameNameAs && (
          <span className="cell-reason" data-status="degraded">
            {t('machine.pendingSameName', { name: m.sameNameAs })}
          </span>
        )}
        {m.status === 'pending' && isAdmin && (
          <span className="row" style={{ gap: 'var(--s-2)', marginTop: 4, flexWrap: 'wrap' }}>
            <button className="btn btn--sm" onClick={() => decide(true)}>
              <Check /> {t('machines.approve')}
            </button>
            <button className="btn btn--sm btn--ghost" onClick={() => decide(false)}>
              <X /> {t('machines.reject')}
            </button>
          </span>
        )}
      </td>
      <td className="hide-lg muted">
        <span className="truncate cell-system" title={m.osVersion}>
          {m.osVersion}
        </span>
      </td>
      <td className="hide-sm">{live ? <PctMeter value={m.cpu.pct} label="CPU" level={levelOf(m.thresholds, 'cpu', null, m.cpu.pct)} /> : <span className="faint">—</span>}</td>
      <td className="hide-md">{live ? <PctMeter value={m.mem.pct} label="RAM" level={levelOf(m.thresholds, 'mem', null, m.mem.pct)} /> : <span className="faint">—</span>}</td>
      <td className="hide-sm">
        {live && disk ? (
          <span className="row" style={{ gap: 'var(--s-2)' }}>
            <span className="mono faint cell-mount">{disk.mount}</span>
            <PctMeter value={disk.pct} label={disk.mount} level={levelOf(m.thresholds, 'disk', disk.mount, disk.pct)} />
          </span>
        ) : (
          <span className="faint">—</span>
        )}
      </td>
      <td className="hide-xl">
        {live && m.gpus.length > 0 ? (
          <span className="row" style={{ gap: 'var(--s-2)' }} title={m.gpus.map((g) => g.name).join(', ')}>
            <PctMeter
              value={m.gpus[0].stale ? null : m.gpus[0].busyPct}
              label={m.gpus[0].name}
              level={levelOf(m.thresholds, 'gpuBusy', String(m.gpus[0].index), m.gpus[0].busyPct)}
            />
          </span>
        ) : (
          <span className="faint">—</span>
        )}
      </td>
      <td className="num hide-md">{live && m.uptimeSeconds != null ? fmt.dur(m.uptimeSeconds * 1000) : ''}</td>
    </tr>
  )
}

// ---------------- Proxmox VE ----------------

/** «VM 101» or «CT 200», as Proxmox names its guests. */
// A machine that runs inside a Proxmox guest shows that guest as a badge; for an admin the
// badge opens the same power menu as the guest's own row, which the inventory hides.
function LinkedGuest({ g }: { g: ProxmoxGuest }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const powerItems = useGuestPower(g)
  const title = t('pve.linked', { ref: guestTag(g, t), name: g.name, node: g.node })
  const text = `${guestTag(g, t)} · ${g.node}`
  return (
    <>
      {isAdmin ? (
        <Menu trigger={<span title={title}>{text}</span>} triggerClass="badge badge--btn" label={t('pve.menu', { name: text })} items={powerItems} />
      ) : (
        <span className="badge" title={title}>
          {text}
        </span>
      )}
      {g.power === 'intermittent' && <span className="faint hide-sm">{t('pve.power.intermittent')}</span>}
    </>
  )
}

function guestTag(g: ProxmoxGuest, t: T) {
  return t(g.kind === 'lxc' ? 'pve.ct' : 'pve.vm', { id: g.vmid })
}

/** The monitor's state when Farranest has one; otherwise what Proxmox says. */
function guestStatus(g: ProxmoxGuest): Status {
  if (g.monitorStatus) return g.monitorStatus
  return g.status === 'running' ? 'up' : g.status === 'stopped' ? 'off' : 'unknown'
}

const ratio = (used: number, total: number) => (total > 0 ? (used / total) * 100 : null)

function ProxmoxInventory({ v }: { v: ProxmoxView }) {
  const { t, fmt } = useI18n()
  const nodes = [...(v.nodes ?? [])].sort((a, b) => a.name.localeCompare(b.name))
  const guests = (v.guests ?? []).filter((g) => !g.template)
  const storage = v.storage ?? []
  const own = guests.filter((g) => !g.machineId)
  // Guests whose node is missing from the read go in a group of their own.
  const known = new Set(nodes.map((n) => n.name))
  const orphans = own.filter((g) => !known.has(g.node)).sort((a, b) => a.vmid - b.vmid)
  const problems = guests.filter((g) => ['down', 'degraded'].includes(guestStatus(g))).length + nodes.filter((n) => n.status !== 'online').length
  return (
    <section className="ax-section" aria-labelledby="pve-title">
      <div className="ax-section__head">
        <h2 className="ax-section__title" id="pve-title">
          Proxmox VE
        </h2>
        <span className="figures">
          <span>{t('pve.fig.nodes', { n: nodes.length })}</span>
          <span>{t('pve.fig.vms', { n: guests.filter((g) => g.kind === 'qemu').length })}</span>
          <span>{t('pve.fig.cts', { n: guests.filter((g) => g.kind === 'lxc').length })}</span>
          {problems > 0 && <span data-tone="down">{t('monitors.fig.attention', { n: problems })}</span>}
          {v.lastRead && <span>{t('pve.lastRead', { when: fmt.rel(v.lastRead) })}</span>}
        </span>
      </div>
      {(v.state === 'error' || v.state === 'refused') && (
        <div className="callout" data-tone="error" role="alert" style={{ marginBottom: 'var(--s-3)' }}>
          <AlertTriangle aria-hidden="true" />
          <span>
            {v.state === 'refused' ? t('pve.excess', { list: (v.excess ?? []).join(', ') }) : v.error} <Link to="/settings/proxmox">{t('pve.openSettings')}</Link>
          </span>
        </div>
      )}
      {(v.state === 'insufficient' || (v.ambiguous ?? []).length > 0) && (
        <div className="stack" style={{ gap: 'var(--s-2)', marginBottom: 'var(--s-3)' }}>
          <Missing v={v} />
          <Ambiguous v={v} />
        </div>
      )}
      {(nodes.length > 0 || orphans.length > 0) && (
        <div className="table-wrap">
          <table className="table machine-table" aria-label={t('pve.guests')}>
            <thead>
              <tr>
                <th>{t('monitors.col.state')}</th>
                <th>{t('monitors.col.name')}</th>
                <th className="hide-sm">CPU</th>
                <th className="hide-md">RAM</th>
                <th className="hide-sm">{t('pve.col.disk')}</th>
                <th data-align="end" className="hide-md">
                  {t('machine.uptime')}
                </th>
                <th>
                  <span className="sr-only">{t('pve.col.actions')}</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {nodes.map((n) => {
                const rows = own.filter((g) => g.node === n.name).sort((a, b) => a.vmid - b.vmid)
                const st: Status = n.monitorStatus ?? (n.status === 'online' ? 'up' : n.status === 'offline' ? 'down' : 'unknown')
                const on = n.status === 'online'
                return (
                  <Fragment key={n.name}>
                    <tr className="table__group">
                      <td colSpan={2}>
                        <span className="row" style={{ gap: 'var(--s-2)' }}>
                          <StatusDot status={st} />
                          {n.name}
                          <span className="faint">{t('pve.nodeCores', { n: n.cores })}</span>
                          {!on && <span className="cell-reason" data-status="down">{t(`pve.node.${n.status}` as Key)}</span>}
                        </span>
                      </td>
                      <td className="num hide-sm">{on ? pct(n.cpuPct) : ''}</td>
                      <td className="num hide-md">{on && n.maxMem > 0 ? `${fmt.bytes(n.mem)} / ${fmt.bytes(n.maxMem)}` : ''}</td>
                      <td className="hide-sm" />
                      <td className="num hide-md">{on && n.uptime > 0 ? fmt.dur(n.uptime * 1000) : ''}</td>
                      <td />
                    </tr>
                    {rows.map((g) => (
                      <GuestRow key={g.ref} g={g} />
                    ))}
                  </Fragment>
                )
              })}
              {orphans.length > 0 && (
                <>
                  <tr className="table__group">
                    <td colSpan={7}>
                      <span className="row" style={{ gap: 'var(--s-2)' }}>
                        <StatusDot status="unknown" />
                        {t('pve.nodeUnknown')}
                      </span>
                    </td>
                  </tr>
                  {orphans.map((g) => (
                    <GuestRow key={g.ref} g={g} />
                  ))}
                </>
              )}
            </tbody>
          </table>
        </div>
      )}
      {storage.length > 0 && (
        <div className="table-wrap" style={{ marginTop: 'var(--s-6)' }}>
          <table className="table table--compact machine-table" aria-label={t('pve.storage')}>
            <thead>
              <tr>
                <th>{t('pve.storage')}</th>
                <th>{t('pve.col.node')}</th>
                <th className="hide-sm">{t('pve.col.type')}</th>
                <th>{t('pve.col.used')}</th>
                <th data-align="end" className="hide-sm">
                  {t('pve.col.total')}
                </th>
              </tr>
            </thead>
            <tbody>
              {storage.map((s) => {
                const used = ratio(s.used, s.total)
                return (
                  <tr key={s.id}>
                    <td>
                      <span className="row" style={{ gap: 'var(--s-2)' }}>
                        <span className="cell-name mono">{s.name}</span>
                        {s.shared && <span className="badge">{t('pve.shared')}</span>}
                        {s.status !== 'available' && s.status !== '' && (
                          <span className="cell-reason" data-status="down">
                            {s.status}
                          </span>
                        )}
                      </span>
                    </td>
                    <td className="muted">{s.node}</td>
                    <td className="mono faint hide-sm">{s.type}</td>
                    <td>
                      <PctMeter value={used} label={s.name} level={used != null && used >= 90 ? 'critical' : used != null && used >= 80 ? 'high' : undefined} />
                    </td>
                    <td className="num hide-sm">{s.total > 0 ? fmt.bytes(s.total) : '—'}</td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}

// The menu item that flips a guest between always on and off from time to time.
function useGuestPower(g: ProxmoxGuest) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const setPower = async (power: Power) => {
    try {
      await api.put(`/proxmox/guests/${g.kind}/${g.vmid}/power`, { power })
      invalidate('/proxmox', true)
      toast({ text: t(power === 'intermittent' ? 'pve.power.setIntermittent' : 'pve.power.setAlways', { name: g.name }) })
    } catch (err) {
      toast({ text: err instanceof ApiError && err.message !== err.code ? err.message : t('error.generic.title'), tone: 'error' })
    }
  }
  if (g.powerInherited)
    return [
      { label: t('pve.power.inherited', { machine: g.powerMachine ?? '' }), disabled: true },
      { label: t('pve.power.always'), onSelect: () => setPower('always') },
    ]
  if (g.power === 'intermittent') return [{ label: t('pve.power.unmark'), onSelect: () => setPower('always') }]
  return [
    { label: t('pve.power.mark'), onSelect: () => setPower('intermittent') },
    ...(g.powerMachine ? [{ label: t('pve.power.agentOnly', { machine: g.powerMachine }), disabled: true }] : []),
  ]
}

function GuestRow({ g }: { g: ProxmoxGuest }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const st = guestStatus(g)
  const running = g.status === 'running'
  const powerItems = useGuestPower(g)
  // Off on purpose is the normal state of that guest: a healthy row carries no message.
  const reason = st === 'off' && g.power === 'intermittent' ? '' : g.reason || (st === 'off' ? t('pve.offAlert') : '')
  const mem = ratio(g.mem, g.maxMem)
  const disk = g.disk > 0 ? ratio(g.disk, g.maxDisk) : null
  return (
    <tr data-status={st}>
      <td style={{ width: '1%' }}>
        <span className="state-cell" data-status={st}>
          <LiveDot status={st} />
          <span className="state-cell__word">
            {t(`status.${st}` as Key)}
            {st !== 'up' && g.monitorSince && ` · ${fmt.since(g.monitorSince)}`}
          </span>
        </span>
      </td>
      <td className="mon-table__name">
        <span className="row" style={{ gap: 'var(--s-2)' }}>
          <span className="cell-name">{g.name}</span>
          <span className="badge">{guestTag(g, t)}</span>
          {g.power === 'intermittent' && <span className="faint hide-sm">{t('pve.power.intermittent')}</span>}
          {g.lock && <span className="badge" data-status="maintenance">{t('pve.lock', { what: g.lock })}</span>}
          {(g.tags ?? []).map((tag) => (
            <span key={tag} className="badge hide-sm">
              {tag}
            </span>
          ))}
        </span>
        {reason && (
          <span className="cell-reason" data-status={st}>
            {reason}
          </span>
        )}
      </td>
      <td className="hide-sm">{running ? <PctMeter value={g.cpuPct} label="CPU" /> : <span className="faint">—</span>}</td>
      <td className="hide-md" title={running ? `${fmt.bytes(g.mem)} / ${fmt.bytes(g.maxMem)}` : undefined}>
        {running ? <PctMeter value={mem} label="RAM" /> : <span className="faint">—</span>}
      </td>
      <td className="hide-sm" title={disk != null ? `${fmt.bytes(g.disk)} / ${fmt.bytes(g.maxDisk)}` : undefined}>
        <PctMeter value={disk} label={t('pve.col.disk')} level={disk != null && disk >= 90 ? 'critical' : disk != null && disk >= 80 ? 'high' : undefined} />
      </td>
      <td className="num hide-md">{running && g.uptime > 0 ? fmt.dur(g.uptime * 1000) : ''}</td>
      <td style={{ width: '1%' }}>
        {isAdmin && (
          <Menu
            trigger={<MoreHorizontal />}
            label={t('pve.menu', { name: g.name })}
            items={powerItems}
          />
        )}
      </td>
    </tr>
  )
}

function EnrollDialog({ onClose }: { onClose: () => void }) {
  const { t, fmt } = useI18n()
  const ref = useRef<HTMLDialogElement>(null)
  const [data, setData] = useState<Enrollment | null>(null)
  const [error, setError] = useState(false)
  const [tab, setTab] = useState<'linux' | 'windows' | 'compose'>('linux')
  useEffect(() => {
    ref.current?.showModal()
    api
      .post<Enrollment>('/agents/enroll')
      .then(setData)
      .catch(() => setError(true))
  }, [])
  const copy = useCopy()
  return (
    <dialog ref={ref} className="dialog dialog--wide" onClose={onClose} aria-labelledby="enroll-title">
      <div className="dialog__body stack">
        <h2 id="enroll-title">{t('machines.add')}</h2>
        <p>{t('enroll.lead')}</p>
        <Segmented<'linux' | 'windows' | 'compose'>
          label={t('enroll.platform')}
          value={tab}
          onChange={setTab}
          options={[
            { value: 'linux', label: 'Linux' },
            { value: 'windows', label: 'Windows' },
            { value: 'compose', label: 'Docker Compose' },
          ]}
        />
        {error ? (
          <ErrorState />
        ) : !data ? (
          <Skeleton h={80} r={10} />
        ) : (
          <>
            {data.insecure && tab !== 'compose' && (
              <div className="callout" role="alert">
                <AlertTriangle />
                <span>{t(tab === 'windows' ? 'enroll.insecureWindows' : 'enroll.insecure')}</span>
              </div>
            )}
            <pre className="code-block" style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-all' }}>
              {data.commands[tab]}
            </pre>
            <div className="row">
              <button className="btn btn--sm" onClick={() => copy(data.commands[tab])}>
                <Copy /> {t('action.copy')}
              </button>
              <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('enroll.expires', { when: fmt.dateTime(data.expiresAt) })}
              </span>
            </div>
            <div className="callout">
              <AlertTriangle />
              <span><Rich text={t(tab === 'windows' ? 'enroll.noteWindows' : 'enroll.note')} /></span>
            </div>
          </>
        )}
      </div>
      <div className="dialog__foot">
        <button className="btn btn--primary" onClick={() => ref.current?.close()}>
          {t('action.close')}
        </button>
      </div>
    </dialog>
  )
}

// ---------------- Detail ----------------

type Tab = 'overview' | 'units' | 'disks' | 'thresholds'

export function MachineDetail({ id, query }: { id: number; query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { toast, failed } = useFeedback()
  const q = useQuery<Machine>(`/machines/${id}`)
  const containers = useQuery<Container[]>(`/containers?machine=${id}`)
  const asked = query.get('tab') as Tab | null
  const wanted: Tab = asked && ['overview', 'units', 'disks', 'thresholds'].includes(asked) ? asked : 'overview'
  const setTab = (k: Tab) => navigate(`/infrastructure/machines/${id}${k === 'overview' ? '' : `?tab=${k}`}`, true)
  const m = q.data
  const back = (
    <Link to="/infrastructure/machines" className="back-link">
      <ArrowLeft /> {t('nav.machines')}
    </Link>
  )
  if (q.error)
    return (
      <div className="page">
        {back}
        <ErrorState error={q.error} onRetry={q.reload} />
      </div>
    )
  if (!m)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={220} h={28} />
        <div style={{ height: 12 }} />
        <Skeleton w={520} h={14} />
        <div style={{ height: 24 }} />
        <Skeleton h={220} r={14} />
      </div>
    )

  const setPower = async (power: Power) => {
    try {
      await api.patch(`/machines/${m.id}`, { power })
    } catch (err) {
      return failed(err)
    }
    q.reload()
    toast({
      text: t('settings.saved'),
      undo: { action: 'machine.update', target: `machine:${m.id}` },
    })
  }
  const live = m.status === 'up' || m.status === 'degraded'
  // A link to a tab this machine doesn't have shows the first one.
  const tabs: [Tab, Key][] = [
    ['overview', 'machine.tab.overview'],
    ...(m.os === 'linux' ? ([['units', 'machine.tab.units'], ['disks', 'machine.tab.disks']] as [Tab, Key][]) : []),
    ['thresholds', 'machine.tab.thresholds'],
  ]
  const tab = tabs.some(([k]) => k === wanted) ? wanted : 'overview'
  const hardware = [
    m.chassis && t(`machine.chassis.${m.chassis}` as Key) !== `machine.chassis.${m.chassis}` ? t(`machine.chassis.${m.chassis}` as Key) : '',
    m.arch,
    m.cpu.cores ? t('machine.coresN', { n: m.cpu.cores }) : '',
  ]
    .filter(Boolean)
    .join(' · ')

  return (
    <div className="page">
      <PageHeader
        back={back}
        title={m.name}
        sub={
          <span className="state-cell" data-status={m.status === 'pending' ? 'unknown' : m.status}>
            <LiveDot status={m.status as Status} />
            <span className="state-cell__word">
              {t(`status.${m.status}` as Key)}
              {m.status !== 'up' && m.status !== 'pending' && ` · ${fmt.since(m.statusSince)}`}
            </span>
            {m.local && <span className="badge">{t('machine.thisHost')}</span>}
          </span>
        }
        actions={
          isAdmin &&
          m.status !== 'pending' && (
            <>
            <DiagnoseButton kind="machine" id={m.id} name={m.name} />
            <HandsOffButton kind="machine" id={m.id} />
            <div className="power-control">
              <div className="row">
                <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                  {t('machine.power')}
                </span>
                <Segmented<Power>
                  label={t('machine.power')}
                  value={m.power}
                  onChange={setPower}
                  options={[
                    { value: 'always', label: t('machine.power.always') },
                    {
                      value: 'intermittent',
                      label: t('machine.power.intermittent'),
                    },
                  ]}
                />
              </div>
              <span className="faint" style={{ fontSize: 'var(--text-xs)' }}>
                {t(m.power === 'always' ? 'machine.power.alwaysHint' : 'machine.power.intermittentHint')}
              </span>
            </div>
            </>
          )
        }
      />
      <HandsOffNote kind="machine" id={m.id} />
      <dl className="kv-strip">
        <div>
          <dt>{t('machine.f.hostname')}</dt>
          <dd className="mono">{m.hostname}</dd>
        </div>
        <div>
          <dt>{t('machine.f.system')}</dt>
          <dd>{m.osVersion || m.os}</dd>
        </div>
        {hardware && (
          <div>
            <dt>{t('machine.f.hardware')}</dt>
            <dd>{hardware}</dd>
          </div>
        )}
        <div>
          <dt>{t('machine.f.agent')}</dt>
          <dd className="mono">{m.agentVersion || '—'}</dd>
        </div>
        <div>
          <dt>{live ? t('machine.uptime') : t('machine.f.lastSeen')}</dt>
          <dd className="mono">{live ? (m.uptimeSeconds == null ? '—' : fmt.dur(m.uptimeSeconds * 1000)) : m.lastSeen ? fmt.rel(m.lastSeen) : '—'}</dd>
        </div>
        {containers.data && containers.data.length > 0 && (
          <div>
            <dt>{t('machine.tab.containers')}</dt>
            <dd>
              <Link to={`/containers?machine=${m.id}`}>{t('machine.containersN', { n: containers.data.length })}</Link>
            </dd>
          </div>
        )}
      </dl>
      {m.status === 'off' && (
        <div className="explain" data-status="off">
          <Info />
          <div>{m.power === 'intermittent' ? t('machine.offNormal') : t('machine.offAlert')}</div>
        </div>
      )}
      {m.truncated && m.truncated.length > 0 && (
        <div className="explain" data-status="degraded">
          <Info />
          <div>{t('machine.truncated', { list: m.truncated.map((k) => t(`machine.truncated.${k}`)).join(', ') })}</div>
        </div>
      )}
      {m.os !== 'windows' && (m.commands === 'ready' || m.commands === 'disabled' || m.commands === 'old') && (
        <p className="faint" style={{ fontSize: 'var(--text-xs)', marginBottom: 'var(--s-4)' }}>
          {t('machine.commands')}: {t(`machine.commands.${m.commands}`)}
        </p>
      )}
      {m.os === 'windows' && (
        <div className="explain">
          <Info />
          <div>{t('machine.windows')}</div>
        </div>
      )}
      {m.status === 'pending' ? (
        <PendingBox m={m} onDecided={(ok) => (ok ? q.reload() : navigate('/infrastructure/machines'))} />
      ) : (
        <>
      <div className="tabs" role="tablist" aria-label={m.name} style={{ marginBottom: 'var(--s-4)' }}>
        {tabs.map(([k, label]) => (
          <button key={k} role="tab" aria-selected={tab === k} onClick={() => setTab(k)}>
            {t(label)}
          </button>
        ))}
      </div>
      {tab === 'overview' && <Overview m={m} />}
      {tab === 'units' && <UnitList m={m} />}
      {tab === 'disks' && <DiskList m={m} />}
      {tab === 'thresholds' && <Thresholds m={m} />}
        </>
      )}
    </div>
  )
}

function PendingBox({ m, onDecided }: { m: Machine; onDecided: (approved: boolean) => void }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const decide = useDecide(m, onDecided)
  return (
    <div className="explain">
      <Info />
      <div className="stack" style={{ gap: 'var(--s-2)' }}>
        <div>
          <strong>{t('machine.pendingTitle')}</strong>
          <div>{t('machine.pendingBody')}</div>
          {m.sameNameAs && (
            <div style={{ color: 'var(--warn)' }}>{t('machine.pendingSameName', { name: m.sameNameAs })}</div>
          )}
        </div>
        <div style={{ fontSize: 'var(--text-sm)' }}>
          {t('machine.fingerprint')} <span className="mono">{m.fingerprint}</span>
        </div>
        {isAdmin && (
          <div className="row" style={{ gap: 'var(--s-2)', flexWrap: 'wrap' }}>
            <button className="btn btn--sm" onClick={() => decide(true)}>
              <Check /> {t('machines.approve')}
            </button>
            <button className="btn btn--sm btn--ghost" onClick={() => decide(false)}>
              <X /> {t('machines.reject')}
            </button>
          </div>
        )}
      </div>
    </div>
  )
}

/** The firing level of a value against this machine's thresholds for a metric (and target, for disks). */
function levelOf(ths: Threshold[] | undefined, metric: string, target: string | null, v: number | null | undefined) {
  if (v == null || !ths) return undefined
  const hit = ths.filter((x) => x.enabled && x.metric === metric && (x.target ?? null) === target && v >= x.above)
  if (hit.some((x) => x.severity === 'critical')) return 'critical'
  return hit.length ? 'high' : undefined
}

function alertAt(ths: Threshold[] | undefined, metric: string, target: string | null = null) {
  const own = (ths ?? []).filter((x) => x.enabled && x.metric === metric && (x.target ?? null) === target)
  return own.length ? Math.min(...own.map((x) => x.above)) : undefined
}

function Bar({ value, level, label }: { value: number | null; level?: string; label: string }) {
  return (
    <span
      className="meter__bar"
      role="meter"
      aria-label={label}
      aria-valuenow={value == null ? undefined : Math.round(value)}
      aria-valuemin={0}
      aria-valuemax={100}
    >
      {value != null && <span className="meter__fill" data-level={level} style={{ width: `${Math.min(100, value)}%` }} />}
    </span>
  )
}

const shared = (g: Gpu) => g.vendor === 'amd' && g.gttTotal != null

/** Current readings and history of one GPU; only rendered for machines that report one. */
function GpuBlock({ m, g, live, ths, cards }: { m: Machine; g: Gpu; live: boolean; ths: Threshold[] | undefined; cards: React.ReactNode[] | null }) {
  const { t, fmt } = useI18n()
  const fresh = live && !g.stale
  const idx = String(g.index)
  const vram = g.vramTotal ? ((g.vramUsed ?? 0) / g.vramTotal) * 100 : null
  const gtt = g.gttTotal ? ((g.gttUsed ?? 0) / g.gttTotal) * 100 : null
  const tempAlert = alertAt(ths, 'gpuTemp', idx)
  return (
    <section className="gpu-block" aria-labelledby={`gpu-${g.index}`}>
      <div className="row gpu-block__head">
        <h3 className="section-title" id={`gpu-${g.index}`} title={g.vendor === 'amd' ? 'amdgpu · sysfs' : 'NVML'}>
          {m.gpus.length > 1 ? `GPU ${g.index} · ` : 'GPU · '}
          {g.name}
        </h3>
        {live && g.stale && (
          <span className="badge" data-status="degraded" title={t('machine.staleHint')}>
            {t('machine.stale')}
          </span>
        )}
      </div>
      {live && (
        <dl className="figure-row figure-row--meters">
          <div>
            <dt>{t('machine.gpuUse')}</dt>
            <dd className="num">{fresh ? pct(g.busyPct) : '—'}</dd>
            {fresh && <Bar value={g.busyPct} level={levelOf(ths, 'gpuBusy', idx, g.busyPct)} label={t('machine.gpuUse')} />}
          </div>
          <div>
            <dt>{t('machine.vram')}</dt>
            <dd className="num">{fresh ? pct(vram) : '—'}</dd>
            {fresh && (
              <>
                <Bar value={vram} level={shared(g) ? undefined : levelOf(ths, 'gpuMem', idx, vram)} label={t('machine.vram')} />
                <span className="figure-row__sub">{t('machine.ofTotal', { used: fmt.bytes(g.vramUsed), total: fmt.bytes(g.vramTotal) })}</span>
              </>
            )}
          </div>
          {shared(g) && (
            <div>
              <dt>{t('machine.gtt')}</dt>
              <dd className="num">{fresh ? pct(gtt) : '—'}</dd>
              {fresh && (
                <>
                  <Bar value={gtt} label={t('machine.gtt')} />
                  <span className="figure-row__sub">{t('machine.ofTotal', { used: fmt.bytes(g.gttUsed), total: fmt.bytes(g.gttTotal) })}</span>
                </>
              )}
            </div>
          )}
          {g.tempC != null && (
            <div>
              <dt>{t('machine.temp')}</dt>
              <dd className="num">{fresh ? `${Math.round(g.tempC)} °C` : '—'}</dd>
              <span className="figure-row__sub">{tempAlert != null ? t('chart.alertAt', { v: `${tempAlert} °C` }) : t('machine.noAlertSet')}</span>
            </div>
          )}
          {g.powerW != null && (
            <div>
              <dt>{t('machine.power.w')}</dt>
              <dd className="num">{fresh ? `${Math.round(g.powerW)} W` : '—'}</dd>
            </div>
          )}
        </dl>
      )}
      <div className="chart-grid chart-grid--2">{cards ?? [0, 1].map((i) => <Skeleton key={i} h={180} r={8} />)}</div>
    </section>
  )
}

function Overview({ m }: { m: Machine }) {
  const { t, fmt } = useI18n()
  const [range, setRange] = useState<Range>('24h')
  const incidents = useQuery<Incident[]>(`/incidents?machineId=${m.id}`)
  const ths = useQuery<Threshold[]>(`/machines/${m.id}/thresholds`).data
  const keys = ['cpu', 'mem', 'memPressure', 'cpuTemp', ...m.gpus.flatMap((g) => ['busy', 'mem', 'temp', 'power'].map((k) => `gpu${g.index}.${k}`))]
  const series = useQuery<MetricSeries>(`/machines/${m.id}/metrics?range=${range}&metrics=${keys.join(',')}`)
  const pick = (k: string) => (series.data?.points ?? []).map((p) => ({ t: p.t, v: p.v[k] ?? null }))
  const live = m.status === 'up' || m.status === 'degraded'
  const open = (incidents.data ?? []).filter((i) => !i.endedAt && i.suppressedBy == null)
  const strip = (s: string) => (s.startsWith(`${m.name} · `) ? s.slice(m.name.length + 3) : s)
  const p = (v: number) => `${Math.round(v)} %`
  const deg = (v: number) => `${Math.round(v)} °C`

  const charts: {
    key: string
    label: string
    format: (v: number) => string
    max?: number
    alert?: number
  }[] = [
    {
      key: 'cpu',
      label: 'CPU',
      format: p,
      max: 100,
      alert: alertAt(ths, 'cpu'),
    },
    {
      key: 'mem',
      label: t('machine.memory'),
      format: p,
      max: 100,
      alert: alertAt(ths, 'mem'),
    },
    {
      key: 'memPressure',
      label: t('metric.memPressure'),
      format: p,
      max: 100,
      alert: alertAt(ths, 'memPressure'),
    },
    {
      key: 'cpuTemp',
      label: t('machine.cpuTemp'),
      format: deg,
      alert: alertAt(ths, 'cpuTemp'),
    },
  ]

  const gpuCharts = (g: Gpu) => {
    const name = m.gpus.length > 1 ? `GPU ${g.index}` : 'GPU'
    return [
      { key: `gpu${g.index}.busy`, label: t('machine.gpuBusy', { name }), format: p, max: 100, alert: alertAt(ths, 'gpuBusy', String(g.index)) },
      { key: `gpu${g.index}.mem`, label: t(shared(g) ? 'machine.gpuMemShared' : 'machine.gpuMem', { name }), format: p, max: 100, alert: alertAt(ths, 'gpuMem', String(g.index)) },
      { key: `gpu${g.index}.temp`, label: t('machine.gpuTemp', { name }), format: deg, alert: alertAt(ths, 'gpuTemp', String(g.index)) },
      { key: `gpu${g.index}.power`, label: t('machine.gpuPower', { name }), format: (v: number) => `${Math.round(v)} W` },
    ]
  }
  // A series with no points in the range is left out rather than drawn empty.
  const rangeName = t(`range.${range}`)
  const chartCards = (list: typeof charts) =>
    list
      .filter((c) => pick(c.key).some((x) => x.v != null))
      .map((c) => (
        <div key={c.key} className="panel chart-card">
          <div className="chart-card__head">
            <span>{c.label}</span>
            <span className="faint">{rangeName}</span>
          </div>
          <SeriesChart points={pick(c.key)} format={c.format} max={c.max} label={`${c.label} · ${rangeName}`} range={range} height={150} threshold={c.alert} />
        </div>
      ))

  return (
    <>
      {open.length > 0 && (
        <section className="panel" style={{ marginBottom: 'var(--s-4)' }} aria-labelledby="alerts-title">
          <div className="panel__header">
            <h2 className="panel__title" id="alerts-title">
              {t('machine.alertsTitle')} <span className="faint num">{open.length}</span>
            </h2>
          </div>
          <table className="table">
            <tbody>
              {open.map((i) => (
                <tr key={i.id}>
                  <td style={{ width: '1%' }}>
                    <StatusDot status={i.status} />
                  </td>
                  <td>
                    <span className="cell-name">{strip(i.monitorName)}</span>
                    <span className="cell-reason" data-status={i.status} style={{ maxWidth: 'none' }}>
                      {i.message}
                    </span>
                  </td>
                  <td className="num">{fmt.since(i.startedAt)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}

      {live && (
        <dl className="figure-row figure-row--meters">
          <div>
            <dt>CPU</dt>
            <dd className="num">{pct(m.cpu.pct)}</dd>
            <Bar value={m.cpu.pct} level={levelOf(ths, 'cpu', null, m.cpu.pct)} label="CPU" />
            <span className="figure-row__sub">
              {m.cpu.load1 != null ? `${t('machine.load', { v: fmt.num2(m.cpu.load1) })} · ` : ''}
              {t('machine.coresN', { n: m.cpu.cores })}
            </span>
          </div>
          <div>
            <dt>{t('machine.memory')}</dt>
            <dd className="num">{pct(m.mem.pct)}</dd>
            <Bar value={m.mem.pct} level={levelOf(ths, 'mem', null, m.mem.pct)} label={t('machine.memory')} />
            <span className="figure-row__sub">
              {t('machine.ofTotal', {
                used: fmt.bytes(m.mem.usedBytes),
                total: fmt.bytes(m.mem.totalBytes),
              })}
            </span>
          </div>
          {m.swap.totalBytes > 0 && (
            <div>
              <dt>Swap</dt>
              <dd className="num">{pct(m.swap.pct)}</dd>
              <Bar value={m.swap.pct} level={levelOf(ths, 'swap', null, m.swap.pct)} label="Swap" />
              <span className="figure-row__sub">
                {t('machine.ofTotal', {
                  used: fmt.bytes(m.swap.usedBytes),
                  total: fmt.bytes(m.swap.totalBytes),
                })}
              </span>
            </div>
          )}
          {m.memPressurePct != null && (
            <div>
              <dt>{t('metric.memPressure')}</dt>
              <dd className="num">{pct(m.memPressurePct)}</dd>
              <Bar value={m.memPressurePct} level={levelOf(ths, 'memPressure', null, m.memPressurePct)} label={t('metric.memPressure')} />
              <span className="figure-row__sub">{t('machine.memPressureHint')}</span>
            </div>
          )}
          <div>
            <dt>{t('machine.cpuTemp')}</dt>
            <dd className="num">{m.cpu.tempC != null ? deg(m.cpu.tempC) : '—'}</dd>
            <span className="figure-row__sub">
              {m.os === 'windows' ? t('machine.cpuTempWindows') : alertAt(ths, 'cpuTemp') != null ? t('chart.alertAt', { v: deg(alertAt(ths, 'cpuTemp')!) }) : t('machine.noAlertSet')}
            </span>
          </div>
          <div>
            <dt>{t('machine.network')}</dt>
            <dd className="num">{t('machine.netInOut', { in: fmt.rate(m.net.rxBps), out: fmt.rate(m.net.txBps) })}</dd>
          </div>
        </dl>
      )}

      <section className="machine-charts" aria-labelledby="hist-title">
        <div className="row" style={{ marginBottom: 'var(--s-3)' }}>
          <h2 className="section-title" id="hist-title">
            {t('machine.history')}
          </h2>
          <span className="spacer" />
          <Segmented
            label={t('monitor.range')}
            value={range}
            onChange={setRange}
            options={[
              { value: '24h', label: '24 h' },
              { value: '7d', label: t('range.7d') },
              { value: '30d', label: t('range.30d') },
              { value: '1y', label: t('range.1y') },
            ]}
          />
        </div>
        <div className="chart-grid chart-grid--2">
          {series.error ? (
            <ErrorState error={series.error} onRetry={series.reload} />
          ) : !series.data ? (
            [0, 1, 2, 3].map((i) => <Skeleton key={i} h={180} r={8} />)
          ) : (
            chartCards(charts)
          )}
        </div>
        {series.data && chartCards(charts).length === 0 && m.gpus.every((g) => chartCards(gpuCharts(g)).length === 0) && (
          <EmptyState icon={<Server />} title={t('machine.noHistory')} body={t('machine.noHistoryBody')} />
        )}
        {m.gpus.map((g) => (
          <GpuBlock key={g.index} m={m} g={g} live={live} ths={ths} cards={series.data ? chartCards(gpuCharts(g)) : null} />
        ))}
      </section>

      <section className="panel" aria-labelledby="fs-title">
        <div className="panel__header">
          <h2 className="panel__title" id="fs-title">
            {t('machine.filesystems')}
          </h2>
        </div>
        <table className="table">
          <thead>
            <tr>
              <th>{t('machine.col.mount')}</th>
              <th data-align="end">{t('machine.col.used')}</th>
              <th data-align="end">{t('machine.col.size')}</th>
              <th>{t('machine.col.full')}</th>
              <th data-align="end" className="hide-sm">
                {t('machine.col.io')}
              </th>
            </tr>
          </thead>
          <tbody>
            {m.disks.map((d) => (
              <tr key={d.mount}>
                <td className="mono">{d.mount}</td>
                <td className="num">{fmt.bytes(d.usedBytes)}</td>
                <td className="num">{fmt.bytes(d.totalBytes)}</td>
                <td style={{ width: '40%' }}>
                  <span className="pct-meter pct-meter--wide">
                    <span className="num">{pct(d.pct)}</span>
                    <Bar value={d.pct} level={levelOf(ths, 'disk', d.mount, d.pct)} label={d.mount} />
                  </span>
                </td>
                <td className="num hide-sm">{live && d.readBps != null ? `${fmt.rate(d.readBps)} / ${fmt.rate(d.writeBps)}` : '—'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </section>
    </>
  )
}

/** One labelled figure inside a `dl.figure-row`. */
function Fig({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <div>
      <dt>{label}</dt>
      <dd className="num">{value}</dd>
      {sub && <span className="figure-row__sub">{sub}</span>}
    </div>
  )
}

export function Kpi({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return (
    <div className="kpi">
      <div className="kpi__label">{label}</div>
      <div className="kpi__value">{value}</div>
      {sub && (
        <div className="faint num" style={{ fontSize: 'var(--text-xs)', marginTop: 2 }}>
          {sub}
        </div>
      )}
    </div>
  )
}

// ---------------- Containers ----------------

const STATE_STATUS: Record<Container['state'], Status> = {
  running: 'up',
  exited: 'down',
  dead: 'down',
  restarting: 'degraded',
  paused: 'paused',
  created: 'unknown',
}
export function containerStatus(c: Container): Status {
  if (c.state === 'running' && c.health === 'unhealthy') return 'down'
  if (c.state === 'running' && c.health === 'starting') return 'degraded'
  return STATE_STATUS[c.state]
}

export function useContainerActions() {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  return async (c: Container, action: 'start' | 'stop' | 'restart') => {
    if (action !== 'start') {
      const ok = await confirm({
        title: t(`container.${action}Title` as Key, { name: c.name }),
        body: t(`container.${action}Body` as Key),
        action: t(`container.${action}` as Key),
        danger: action === 'stop',
      })
      if (!ok) return
    }
    try {
      await act(`/containers/${encodeURIComponent(c.id)}/${action}`)
      invalidate('/containers')
      invalidate('/machines')
      toast({ text: t(`container.${action}Done` as Key, { name: c.name }) })
    } catch (e) {
      toast({
        text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'),
        tone: 'error',
      })
    }
  }
}

export function ContainerDetail({ id }: { id: string }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const q = useQuery<Container>(`/containers/${encodeURIComponent(id)}`)
  const run = useContainerActions()
  const c = q.data
  const upd = useQuery<UpdateItem[]>('/updates').data?.find((u) => u.containerId === id)
  const updLine = useStateLine()
  const back = (
    <Link to="/containers" className="back-link">
      <ArrowLeft /> {t('nav.containers')}
    </Link>
  )
  if (q.error)
    return (
      <div className="page">
        {back}
        <ErrorState error={q.error} onRetry={q.reload} />
      </div>
    )
  if (!c)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={220} h={28} />
        <div style={{ height: 20 }} />
        <Skeleton h={360} r={14} />
      </div>
    )
  return (
    <div className="page">
      <PageHeader
        back={back}
        title={c.name}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <StatusBadge status={containerStatus(c)} />
            <span className="mono faint truncate">{c.image}</span>
          </span>
        }
        actions={
          <>
            <DiagnoseButton kind="container" id={c.id} name={c.name} />
            <HandsOffButton kind="container" id={c.id} />
            {can('restart') &&
              (c.state === 'running' ? (
                <>
                  <button className="btn" onClick={() => run(c, 'restart')} {...lock}>
                    <RotateCw /> {t('container.restart')}
                  </button>
                  <button className="btn" onClick={() => run(c, 'stop')} {...lock}>
                    <Square /> {t('container.stop')}
                  </button>
                </>
              ) : (
                <button className="btn btn--primary" onClick={() => run(c, 'start')} {...lock}>
                  <Play /> {t('container.start')}
                </button>
              ))}
          </>
        }
      />
      <HandsOffNote kind="container" id={c.id} />
      <dl className="figure-row">
        <div>
          <dt>CPU</dt>
          <dd className="num">{fmt.pct(c.cpuPct, 1)}</dd>
        </div>
        <div>
          <dt>RAM</dt>
          <dd className="num">{fmt.bytes(c.memBytes)}</dd>
          {c.memLimitBytes ? <span className="figure-row__sub">{`${t('container.limit')} ${fmt.bytes(c.memLimitBytes)}`}</span> : null}
        </div>
        <div>
          <dt>{t('container.net')}</dt>
          <dd className="num">↓ {fmt.rate(c.netRxBps)}</dd>
          <span className="figure-row__sub">↑ {fmt.rate(c.netTxBps)}</span>
        </div>
        <div>
          <dt>{t('container.restarts')}</dt>
          <dd className="num">{c.restartCount}</dd>
          {c.startedAt && <span className="figure-row__sub">{t('container.startedAt', { when: fmt.rel(c.startedAt) })}</span>}
        </div>
      </dl>
      {upd && (upd.available || upd.state === 'failed' || upd.state === 'error') && (
        <div className="explain" data-status={upd.state === 'failed' || upd.state === 'error' ? 'down' : undefined}>
          {upd.state === 'failed' || upd.state === 'error' ? <AlertTriangle /> : <ArrowUpCircle />}
          <div>
            {upd.available && upd.state !== 'available' && `${t('upd.line.available', { tag: upd.available.tag })} · `}
            {updLine(upd)} · <Link to={`/containers/${encodeURIComponent(c.id)}/update`}>{t('upd.openUpdate')}</Link>
          </div>
        </div>
      )}
      <dl className="kv-strip" style={{ marginTop: 0, marginBottom: 'var(--s-2)' }}>
        {c.composeProject && (
          <div>
            <dt>{t('container.compose')}</dt>
            <dd className="mono">
              {c.composeProject}/{c.composeService}
            </dd>
          </div>
        )}
        {c.ports.length > 0 && (
          <div>
            <dt>{t('container.ports')}</dt>
            <dd className="mono">{c.ports.join(', ')}</dd>
          </div>
        )}
        {c.monitorId && (
          <div>
            <dd>
              <Link to={`/monitors/${c.monitorId}`}>{t('home.viewUptime')}</Link>
            </dd>
          </div>
        )}
      </dl>
      <p className="faint" style={{ fontSize: 'var(--text-sm)', margin: '0 0 var(--s-4)' }}>
        {t('container.gitops')}
      </p>
      {can('logs') ? (
        <LogViewer path={`/containers/${encodeURIComponent(c.id)}/logs`} live />
      ) : (
        <ErrorState error={new ApiError(403, { error: 'forbidden' })} />
      )}
    </div>
  )
}

// ---------------- Logs ----------------

interface LogLine {
  t?: string | number
  stream?: 'stdout' | 'stderr'
  line: string
}

function asLine(d: unknown): LogLine {
  if (typeof d === 'string') return { line: d }
  const o = d as Partial<LogLine> & { text?: string; message?: string }
  return {
    t: o.t,
    stream: o.stream,
    line: o.line ?? o.text ?? o.message ?? '',
  }
}

/** Logs are untrusted text: rendered as plain text only, never as HTML or links. */
export function LogViewer({ path, live }: { path: string; live?: boolean }) {
  const { t, fmt } = useI18n()
  const [q, setQ] = useState('')
  const [applied, setApplied] = useState('')
  const [lines, setLines] = useState<LogLine[]>([])
  const [paused, setPaused] = useState(false)
  const [state, setState] = useState<'loading' | 'ok' | 'error'>('loading')
  const box = useRef<HTMLDivElement>(null)
  const stick = useRef(true)
  const pausedRef = useRef(paused)
  pausedRef.current = paused
  // Lines that arrive while paused, shown on resume.
  const held = useRef<LogLine[]>([])
  const togglePause = () => {
    if (paused) {
      const late = held.current.splice(0)
      setLines((ls) => [...ls, ...late].slice(-2000))
    }
    setPaused(!paused)
  }

  useEffect(() => {
    const id = window.setTimeout(() => setApplied(q), 300)
    return () => window.clearTimeout(id)
  }, [q])

  useEffect(() => {
    let closed = false
    let close = () => {}
    setState('loading')
    held.current = []
    api
      .get<{ lines: unknown[] }>(`${path}?lines=300${applied ? `&q=${encodeURIComponent(applied)}` : ''}`)
      .then((r) => {
        if (closed) return
        setLines(r.lines.map(asLine))
        setState('ok')
        if (!live) return
        close = stream(`${path}/stream${applied ? `?q=${encodeURIComponent(applied)}` : ''}`, (d) => {
          if (pausedRef.current) held.current = [...held.current.slice(-1999), asLine(d)]
          else setLines((ls) => [...ls.slice(-1999), asLine(d)])
        })
      })
      .catch(() => !closed && setState('error'))
    return () => {
      closed = true
      close()
    }
  }, [path, applied, live])

  useEffect(() => {
    if (stick.current && box.current) box.current.scrollTop = box.current.scrollHeight
  }, [lines])

  const mark = (text: string) => {
    if (!applied) return text
    const parts: ReactNode[] = []
    const lower = text.toLowerCase()
    const needle = applied.toLowerCase()
    let i = 0
    let at = lower.indexOf(needle)
    while (at !== -1) {
      parts.push(text.slice(i, at), <mark key={at}>{text.slice(at, at + needle.length)}</mark>)
      i = at + needle.length
      at = lower.indexOf(needle, i)
    }
    parts.push(text.slice(i))
    return parts
  }

  return (
    <section className="panel" aria-labelledby="logs-title">
      <div className="panel__header" style={{ flexWrap: 'wrap' }}>
        <h2 className="panel__title" id="logs-title">
          {t('container.logs')}
        </h2>
        {live && (
          <span className="badge" data-status={paused ? 'paused' : 'up'}>
            {paused ? t('logs.paused') : t('logs.live')}
          </span>
        )}
        <span className="spacer" />
        <div className="search-input" style={{ width: 240 }}>
          <Search />
          <input
            className="input"
            type="search"
            placeholder={t('logs.search')}
            aria-label={t('logs.search')}
            value={q}
            onChange={(e) => setQ(e.target.value)}
          />
        </div>
        {live && (
          <button className="btn" onClick={togglePause} aria-pressed={paused}>
            {paused ? <Play /> : <Pause />} {paused ? t('logs.resume') : t('logs.pause')}
          </button>
        )}
      </div>
      <div
        className="logs"
        ref={box}
        tabIndex={0}
        role="log"
        aria-live="off"
        aria-label={t('container.logs')}
        onScroll={(e) => {
          const el = e.currentTarget
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24
        }}
      >
        {state === 'loading' && <Skeleton h={200} r={8} />}
        {state === 'error' && <ErrorState />}
        {state === 'ok' && lines.length === 0 && <p className="faint">{applied ? t('logs.noMatch', { q: applied }) : t('logs.empty')}</p>}
        {lines.map((l, i) => (
          <div key={i} className="logs__line" data-stream={l.stream}>
            {l.t != null && <span className="logs__t">{fmt.time(l.t, true)}</span>}
            <span>{mark(l.line)}</span>
          </div>
        ))}
      </div>
      <div className="panel__foot faint" style={{ fontSize: 'var(--text-xs)' }}>
        {t('logs.untrusted')}
      </div>
    </section>
  )
}

// ---------------- systemd ----------------

const UNIT_STATUS: Record<Unit['activeState'], Status> = {
  active: 'up',
  inactive: 'off',
  failed: 'down',
  activating: 'degraded',
  deactivating: 'degraded',
  reloading: 'degraded',
}

function UnitList({ m }: { m: Machine }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { confirm, toast } = useFeedback()
  const q = useQuery<Unit[]>(`/machines/${m.id}/units`)
  const [open, setOpen] = useState<string | null>(null)
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!q.data) return <Skeleton h={200} r={14} />
  if (q.data.length === 0)
    return (
      <div className="panel">
        <EmptyState icon={<Server />} title={t('unit.emptyTitle')} body={t('unit.emptyBody')} />
      </div>
    )

  const restart = async (u: Unit) => {
    const ok = await confirm({
      title: t('unit.restartTitle', { name: u.name }),
      body: t('unit.restartBody'),
      action: t('container.restart'),
    })
    if (!ok) return
    try {
      await act(`/machines/${m.id}/units/${encodeURIComponent(u.name)}/restart`)
      q.reload()
      toast({ text: t('container.restartDone', { name: u.name }) })
    } catch (e) {
      toast({
        text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'),
        tone: 'error',
      })
    }
  }

  const anyRestarts = q.data.some((u) => u.restarts > 0)
  return (
    <>
      <p className="muted" style={{ marginBottom: 'var(--s-3)', fontSize: 'var(--text-sm)' }}>
        <Rich text={t('unit.intro')} />
      </p>
      <div className="table-wrap" style={{ marginBottom: 'var(--s-4)' }}>
        <table className="table table--compact">
          <thead>
            <tr>
              <th>{t('unit.name')}</th>
              <th>{t('container.state')}</th>
              <th>{t('container.ports')}</th>
              {anyRestarts && <th data-align="end">{t('container.restarts')}</th>}
              <th />
            </tr>
          </thead>
          <tbody>
            {q.data.map((u) => (
              <tr key={u.name}>
                <td>
                  <span className="mono cell-name" style={{ fontWeight: 400 }}>
                    {u.name}
                  </span>
                  <span className="cell-reason">{u.description}</span>
                </td>
                <td>
                  <span className="state-cell" data-status={UNIT_STATUS[u.activeState]}>
                    <StatusDot status={UNIT_STATUS[u.activeState]} />
                    <span className="state-cell__word">
                      {t(`unit.state.${u.activeState}` as Key)} <span className="faint mono">{u.subState}</span>
                    </span>
                  </span>
                  {u.since && <span className="cell-reason">{fmt.rel(u.since)}</span>}
                </td>
                <td className="mono cell-target">{u.ports.join(', ') || '—'}</td>
                {anyRestarts && <td className="num">{u.restarts}</td>}
                <td style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                  {can('logs') && (
                    <button className="btn btn--sm btn--ghost" onClick={() => setOpen(open === u.name ? null : u.name)} aria-expanded={open === u.name}>
                      <ScrollText /> {t('unit.journal')}
                    </button>
                  )}
                  {can('restart') && (
                    <button
                      className="btn btn--sm btn--ghost"
                      disabled={!u.restartable}
                      title={u.restartable ? undefined : plainRich(t('unit.notRestartable'))}
                      onClick={() => restart(u)}
                      {...lock}
                    >
                      <RotateCw /> {t('container.restart')}
                    </button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {open && <LogViewer key={open} path={`/machines/${m.id}/units/${encodeURIComponent(open)}/logs`} />}
    </>
  )
}

// ---------------- Disks (SMART) ----------------

// Marketing capacity (decimal), as printed on the disk: «2 TB», not «1.8 TB».
function capacity(n: number) {
  if (n >= 1e12) return `${+(n / 1e12).toFixed(n >= 1e13 ? 0 : 1)} TB`
  return `${Math.round(n / 1e9)} GB`
}

// Counters shown under each disk, in this order; the hub warns when the
// first six rise.
const SMART_COUNTERS: [string, Key][] = [
  ['reallocated', 'smart.c.reallocated'],
  ['pending', 'smart.c.pending'],
  ['uncorrectable', 'smart.c.uncorrectable'],
  ['reportedUncorrect', 'smart.c.reportedUncorrect'],
  ['mediaErrors', 'smart.c.mediaErrors'],
  ['crc', 'smart.c.crc'],
  ['errorLog', 'smart.c.errorLog'],
  ['unsafeShutdowns', 'smart.c.unsafeShutdowns'],
]

function DiskList({ m }: { m: Machine }) {
  const { t } = useI18n()
  const [range, setRange] = useState<Range>('24h')
  const q = useQuery<SmartView>(`/machines/${m.id}/smart?range=${range}`)
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!q.data) return <Skeleton h={240} r={14} />
  const { disks, errors } = q.data
  return (
    <>
      {errors.length > 0 && (
        <div className="explain" data-status="degraded">
          <AlertTriangle />
          <div>
            <div>{t('smart.errors')}</div>
            {errors.map((e) => (
              <div key={e} className="faint mono" style={{ fontSize: 'var(--text-sm)' }}>
                {e}
              </div>
            ))}
          </div>
        </div>
      )}
      {disks.length === 0 ? (
        errors.length === 0 && (
          <div className="panel">
            <EmptyState icon={<HardDrive />} title={t('smart.emptyTitle')} body={t('smart.emptyBody')} />
          </div>
        )
      ) : (
        <>
          <div className="row" style={{ marginBottom: 'var(--s-3)', flexWrap: 'wrap' }}>
            <p
              className="muted"
              style={{
                fontSize: 'var(--text-sm)',
                margin: 0,
                flex: '1 1 320px',
                maxWidth: '70ch',
              }}
            >
              {t('smart.intro')}
            </p>
            <Segmented
              label={t('monitor.range')}
              value={range}
              onChange={setRange}
              options={[
                { value: '24h', label: '24 h' },
                { value: '7d', label: t('range.7d') },
                { value: '30d', label: t('range.30d') },
                { value: '1y', label: t('range.1y') },
              ]}
            />
          </div>
          {disks.map((d) => (
            <DiskPanel key={d.id} d={d} range={range} />
          ))}
        </>
      )}
    </>
  )
}

function DiskPanel({ d, range }: { d: SmartDisk; range: Range }) {
  const { t, fmt } = useI18n()
  const kind = d.type === 'nvme' ? 'NVMe' : d.type === 'mmc' ? 'eMMC' : d.rotationRpm ? `HDD ${d.rotationRpm} rpm` : 'SSD'
  const bad = d.status === 'down' || d.status === 'degraded'
  const c = d.counters
  // smartctl names the test in English («Short offline», «Extended self-test»).
  const testType = (type: string) => (/^short/i.test(type) ? t('smart.test.short') : /^extended/i.test(type) ? t('smart.test.extended') : type)
  const life =
    c.percentUsed != null
      ? {
          label: t('smart.used'),
          value: `${c.percentUsed} %`,
          sub: c.spare != null ? t('smart.spare', { v: c.spare, min: c.spareThreshold ?? '—' }) : undefined,
        }
      : c.lifeTimeA != null
        ? {
            label: t('smart.used'),
            value: d.attributes[0]?.raw ?? '—',
            sub: t('smart.eol', {
              v: d.attributes.find((a) => a.name === 'Pre-EOL Info')?.raw ?? '—',
            }),
          }
        : {
            label: t('smart.cycles'),
            value: d.powerCycles == null ? '—' : fmt.int(d.powerCycles),
            sub: undefined,
          }
  const counters = SMART_COUNTERS.filter(([k]) => c[k] != null)
  const temps = d.history.map((p) => ({ t: p.t, v: p.tempC }))
  return (
    <section className="panel" style={{ marginBottom: 'var(--s-4)' }} aria-label={d.model}>
      <div className="panel__header" style={{ flexWrap: 'wrap' }}>
        <HardDrive size={16} className="muted" />
        <h2 className="panel__title">{d.model}</h2>
        <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
          <span className="mono">{d.device}</span> · {kind} · {capacity(d.capacityBytes)}
        </span>
        <span className="spacer" />
        {d.status === 'up' ? (
          <span className="badge" data-status="up">
            <span className="dot" data-status="up" aria-hidden="true" />
            {t('smart.healthy')}
          </span>
        ) : (
          <StatusBadge status={d.status} />
        )}
      </div>
      <div className="panel__body">
        {bad && d.message && (
          <p
            className="cell-reason"
            data-status={d.status}
            style={{
              fontSize: 'var(--text-sm)',
              maxWidth: 'none',
              marginBottom: 'var(--s-3)',
            }}
          >
            {d.message}
          </p>
        )}
        <dl className="figure-row figure-row--plain">
          <Fig
            label={t('machine.temp')}
            value={d.tempC == null ? '—' : `${Math.round(d.tempC)} °C`}
            sub={d.warnings?.includes('temperature') ? t('smart.tempWarning') : undefined}
          />
          <Fig
            label={t('smart.hours')}
            value={d.powerOnHours == null ? '—' : `${fmt.int(d.powerOnHours)} h`}
            sub={d.powerOnHours == null ? undefined : t('smart.years', { v: fmt.num(d.powerOnHours / 8766) })}
          />
          <Fig label={life.label} value={life.value} sub={life.sub} />
          <Fig
            label={t('smart.selfTest')}
            value={d.selfTest ? (d.selfTest.passed ? t('smart.passed') : d.selfTest.result) : '—'}
            sub={d.selfTest ? `${testType(d.selfTest.type)}${d.selfTest.hours != null ? ` · ${fmt.int(d.selfTest.hours)} h` : ''}` : undefined}
          />
        </dl>
        {counters.length > 0 && (
          <dl className="smart-counters">
            {counters.map(([k, label]) => (
              <div key={k}>
                <dt>{t(label)}</dt>
                <dd className="num">{fmt.int(c[k])}</dd>
              </div>
            ))}
          </dl>
        )}
        {temps.some((p) => p.v != null) && (
          <div style={{ marginTop: 'var(--s-3)' }}>
            <div className="field__label" style={{ marginBottom: 6 }}>
              {t('machine.temp')}
            </div>
            <SeriesChart points={temps} format={(v) => `${Math.round(v)} °C`} max={100} label={`${d.model}: ${t('machine.temp')}`} range={range} height={120} />
          </div>
        )}
        <div className="faint" style={{ fontSize: 'var(--text-xs)', marginTop: 'var(--s-3)' }}>
          {t('smart.meta', {
            serial: d.serial || '—',
            fw: d.firmware || '—',
            when: fmt.rel(d.updatedAt),
          })}
        </div>
        {d.attributes.length > 0 && (
          <details className="smart-attrs">
            <summary>
              {t('smart.attributes')} <span className="faint num">{d.attributes.length}</span>
            </summary>
            <div className="table-wrap">
              <table className="table">
                <thead>
                  <tr>
                    {d.type !== 'nvme' && d.type !== 'mmc' && <th className="num">ID</th>}
                    <th>{t('smart.attr')}</th>
                    {d.type !== 'nvme' && d.type !== 'mmc' && (
                      <>
                        <th className="num">{t('smart.value')}</th>
                        <th className="num">{t('smart.worst')}</th>
                        <th className="num">{t('smart.thresh')}</th>
                      </>
                    )}
                    <th>{t('smart.raw')}</th>
                  </tr>
                </thead>
                <tbody>
                  {d.attributes.map((a, i) => (
                    <tr key={`${a.id ?? ''}-${a.name}-${i}`} data-failing={a.failing || undefined}>
                      {d.type !== 'nvme' && d.type !== 'mmc' && <td className="num faint">{a.id}</td>}
                      <td className="mono">
                        {a.name}
                        {a.failing && (
                          <span className="badge" data-status={a.failing === 'now' ? 'down' : 'degraded'} style={{ marginLeft: 6 }}>
                            {t(a.failing === 'now' ? 'smart.failingNow' : 'smart.failingPast')}
                          </span>
                        )}
                      </td>
                      {d.type !== 'nvme' && d.type !== 'mmc' && (
                        <>
                          <td className="num">{a.value ?? '—'}</td>
                          <td className="num">{a.worst ?? '—'}</td>
                          <td className="num">{a.thresh ?? '—'}</td>
                        </>
                      )}
                      <td className="mono">{a.raw}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          </details>
        )}
      </div>
    </section>
  )
}

// ---------------- Thresholds ----------------

function Thresholds({ m }: { m: Machine }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const q = useQuery<Threshold[]>(`/machines/${m.id}/thresholds`)
  // Only what is being edited: the rest follows the server, which is asked again on coming back to the tab.
  const [edited, setDraft] = useState<Threshold[] | null>(null)
  const [busy, setBusy] = useState(false)
  const draft = edited ?? q.data
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!draft) return <Skeleton h={200} r={14} />
  const set = (i: number, patch: Partial<Threshold>) => setDraft(draft.map((x, k) => (k === i ? { ...x, ...patch } : x)))
  const save = async () => {
    setBusy(true)
    try {
      await api.put(`/machines/${m.id}/thresholds`, draft)
      setQueryData(`/machines/${m.id}/thresholds`, draft)
      setDraft(null)
      q.reload()
      toast({
        text: t('settings.saved'),
        undo: { action: 'thresholds.update', target: `machine:${m.id}` },
      })
    } catch {
      toast({ text: t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const unit = (metric: string) => (/temp/i.test(metric) ? '°C' : '%')
  // A GPU target is its index: only worth naming when there is more than one.
  const targetOf = (th: Threshold) =>
    !th.target ? '' : th.metric.startsWith('gpu') ? (m.gpus.length > 1 ? (m.gpus.find((g) => String(g.index) === th.target)?.name ?? th.target) : '') : th.target
  return (
    <>
      <p
        className="muted"
        style={{
          marginBottom: 'var(--s-3)',
          fontSize: 'var(--text-sm)',
          maxWidth: '70ch',
        }}
      >
        {t('threshold.intro')}
      </p>
      <div className="table-wrap">
        <table className="table">
          <thead>
            <tr>
              <th>{t('threshold.metric')}</th>
              <th>{t('threshold.above')}</th>
              <th>{t('threshold.window')}</th>
              <th>{t('threshold.severity')}</th>
              <th>{t('container.state')}</th>
              <th>{t('threshold.on')}</th>
            </tr>
          </thead>
          <tbody>
            {draft.map((th, i) => {
              const target = targetOf(th)
              const sev = th.severity === 'critical' ? t('threshold.critical') : t('threshold.warning')
              const what = `${t(`metric.${th.metric}` as Key)}${target ? ` ${target}` : ''} (${sev})`
              return (
              <tr key={th.id}>
                <td>
                  {t(`metric.${th.metric}` as Key)}
                  {target && <span className="faint mono"> {target}</span>}
                </td>
                <td>
                  <span className="row">
                    <input
                      className="input num"
                      type="number"
                      style={{ width: 80 }}
                      disabled={!isAdmin}
                      aria-label={`${what}: ${t('threshold.above')}`}
                      value={th.above}
                      onChange={(e) => set(i, { above: Number(e.target.value) })}
                    />
                    <span className="faint">{unit(th.metric)}</span>
                  </span>
                </td>
                <td>
                  <span className="row">
                    <input
                      className="input num"
                      type="number"
                      min={1}
                      style={{ width: 72 }}
                      disabled={!isAdmin}
                      aria-label={`${what}: ${t('threshold.window')}`}
                      value={th.window}
                      onChange={(e) => set(i, { window: Number(e.target.value) })}
                    />
                    <span className="faint">min</span>
                  </span>
                </td>
                <td>{sev}</td>
                <td>
                  {th.status === 'up' || th.status === 'degraded' || th.status === 'down' ? (
                    <span className="badge" data-status={th.status}>
                      <span className="dot" data-status={th.status} aria-hidden="true" />
                      {t(th.status === 'up' ? 'threshold.below' : 'threshold.over')}
                    </span>
                  ) : (
                    <StatusBadge status={th.status} />
                  )}
                </td>
                <td>
                  <Switch checked={th.enabled} disabled={!isAdmin} onChange={(v) => set(i, { enabled: v })} label={`${what}: ${t('threshold.on')}`} />
                </td>
              </tr>
              )
            })}
          </tbody>
        </table>
      </div>
      {isAdmin && (
        <div className="row" style={{ justifyContent: 'flex-end', marginTop: 'var(--s-3)' }}>
          <button className="btn btn--primary" onClick={save} disabled={busy} aria-busy={busy}>
            {t('action.save')}
          </button>
        </div>
      )}
    </>
  )
}
