import { useMemo, useState } from 'react'
import { ArrowLeft, ArrowRight, Package } from 'lucide-react'
import { useQuery } from '../api/store'
import type { AptRun, MachinePackages, MachinePackagesDetail, Status } from '../api/types'
import { EmptyState, ErrorState, PageHeader, Segmented, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Fmt, type Key, type T } from '../i18n'
import { Link } from '../lib/router'
import { AgentErrors, JobList, jobTitle } from './Backups'
import { Kpi } from './Machines'

/**
 * A machine's dot: red when its automatic update failed, amber when security
 * fixes or a reboot are waiting, grey when the agent tells nothing.
 */
function machineStatus(m: MachinePackages): Status {
  if (m.updateJobs.some((j) => j.status === 'down')) return 'down'
  if (!m.reported) return m.updateJobs.length ? m.updateJobs.some((j) => j.status === 'degraded') ? 'degraded' : 'up' : 'unknown'
  if (m.security > 0 || m.rebootRequired || m.updateJobs.some((j) => j.status === 'degraded')) return 'degraded'
  return 'up'
}

/** «unattended-upgrades», «apt-get dist-upgrade» from a history.log Commandline. */
export function aptWho(t: T, r: AptRun) {
  const c = r.command.trim()
  if (/unattended-upgrade/.test(c)) return 'unattended-upgrades'
  return c.replace(/^\/usr\/bin\//, '').replace(/\s+-y\b/, '') || t('sys.unknownCmd')
}

function aptCounts(t: T, r: AptRun) {
  const c = (n: number, many: Key, one: Key) => (n ? t(n === 1 ? one : many, { n }) : null)
  return [c(r.upgraded, 'sys.nUpgraded', 'sys.nUpgraded1'), c(r.installed, 'sys.nInstalled', 'sys.nInstalled1'), c(r.removed, 'sys.nRemoved', 'sys.nRemoved1')]
    .filter(Boolean)
    .join(' · ') || t('sys.nothing')
}

function pendingLine(t: T, fmt: Fmt, m: MachinePackages) {
  if (!m.reported) return t('sys.noReport')
  const parts = [m.pending ? t(m.pending === 1 ? 'sys.pending1' : 'sys.pending', { n: m.pending }) : t('sys.upToDate')]
  if (m.security) parts.push(t('sys.security', { n: m.security }))
  if (m.listsAt) parts.push(t('sys.listsAt', { when: fmt.rel(m.listsAt) }))
  return parts.join(' · ')
}

function SystemRow({ m }: { m: MachinePackages }) {
  const { t, fmt } = useI18n()
  const st = machineStatus(m)
  return (
    <div className="srow" data-status={st}>
      <div className="jrow__main">
        <StatusDot status={st} />
        <div style={{ minWidth: 0 }}>
          <Link to={`/updates/system/${m.machineId}`} className="jrow__name">
            {m.machineName}
          </Link>
          <div className="jrow__meta">{m.osVersion}</div>
          <div className="jrow__line">{pendingLine(t, fmt, m)}</div>
        </div>
      </div>
      <div className="srow__cell">
        {m.reported ? (
          m.rebootRequired ? (
            <>
              <span className="badge" data-status="degraded">
                {t('sys.reboot')}
              </span>
              <span className="faint mono truncate">
                {m.kernel.running} → {m.kernel.newest}
              </span>
            </>
          ) : (
            <span className="faint mono truncate">{m.kernel.running}</span>
          )
        ) : (
          <span className="faint">—</span>
        )}
      </div>
      <div className="srow__cell">
        {m.lastRun ? (
          <>
            <span>{t('sys.lastChange', { when: fmt.rel(m.lastRun.start) })}</span>
            <span className="faint truncate">
              {aptCounts(t, m.lastRun)} · {aptWho(t, m.lastRun)}
            </span>
          </>
        ) : (
          <span className="faint">{m.reported ? t('sys.noHistory') : '—'}</span>
        )}
      </div>
      <div className="srow__cell">
        {m.updateJobs.length === 0 ? (
          <span className="faint">{m.reported ? t('sys.noAutoJob') : ''}</span>
        ) : (
          m.updateJobs.map((j) => (
            <Link key={j.id} to={`/jobs/${j.id}`} className="srow__job">
              <StatusDot status={j.status} />
              <span className="truncate">{jobTitle(j)}</span>
            </Link>
          ))
        )}
      </div>
    </div>
  )
}

export function SystemUpdates() {
  const { t } = useI18n()
  const q = useQuery<MachinePackages[]>('/packages')
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!q.data) return <Skeleton h={240} r={14} />
  if (q.data.length === 0)
    return (
      <div className="panel">
        <EmptyState icon={<Package />} title={t('sys.emptyTitle')} body={t('sys.emptyBody')} />
      </div>
    )
  return (
    <>
      <p className="muted" style={{ fontSize: 'var(--text-sm)', margin: '0 0 var(--s-3)' }}>
        {t('sys.intro')}
      </p>
      <div className="panel">
        <div className="list__head srow srow--head" aria-hidden="true">
          <span>{t('sys.col.machine')}</span>
          <span>{t('sys.col.kernel')}</span>
          <span>{t('sys.col.last')}</span>
          <span>{t('sys.col.auto')}</span>
        </div>
        {q.data.map((m) => (
          <SystemRow key={m.machineId} m={m} />
        ))}
      </div>
    </>
  )
}

type PkgFilter = 'all' | 'security'

export function MachinePackagesPage({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const q = useQuery<MachinePackagesDetail>(`/machines/${id}/packages`)
  const [filter, setFilter] = useState<PkgFilter>('all')
  const [more, setMore] = useState(false)
  const pkgs = useMemo(() => (q.data?.pendingPkgs ?? []).filter((p) => filter === 'all' || p.security).sort((a, b) => Number(b.security) - Number(a.security) || a.name.localeCompare(b.name)), [q.data, filter])
  const back = (
    <Link to="/updates?v=system" className="back-link">
      <ArrowLeft /> {t('sys.title')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  const m = q.data
  if (!m)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton h={28} w="40%" />
        <div style={{ height: 16 }} />
        <Skeleton h={240} r={14} />
      </div>
    )
  const history = more ? m.history : m.history.slice(0, 15)
  return (
    <div className="page" style={{ maxWidth: 1080 }}>
      {back}
      <PageHeader title={m.machineName} sub={`${m.osVersion}${m.manager ? ` · ${m.manager}` : ''}`} />
      {m.errors.length > 0 && <AgentErrors errors={{ [m.machineName]: m.errors }} />}
      {!m.reported ? (
        <div className="panel">
          <EmptyState icon={<Package />} title={t('sys.noReportTitle')} body={t('sys.noReportBody')} />
        </div>
      ) : (
        <>
          <div className="kpis">
            <Kpi label={t('sys.k.pending')} value={String(m.pending)} sub={m.security ? t('sys.security', { n: m.security }) : t('sys.k.noSecurity')} />
            <Kpi label={t('sys.k.kernel')} value={m.kernel.running || '—'} sub={m.rebootRequired ? t('sys.k.rebootTo', { v: m.kernel.newest }) : t('sys.k.newest')} />
            <Kpi label={t('sys.k.last')} value={m.lastRun ? fmt.rel(m.lastRun.start) : '—'} sub={m.lastRun ? aptCounts(t, m.lastRun) : t('sys.noHistory')} />
            <Kpi label={t('sys.k.lists')} value={m.listsAt ? fmt.rel(m.listsAt) : '—'} sub={t('sys.k.listsSub')} />
          </div>
          {m.updateJobs.length > 0 && <JobList jobs={m.updateJobs} byMachine={false} />}
          <section className="panel table-wrap" style={{ marginBottom: 'var(--s-4)' }}>
            <div className="panel__header">
              <h2 className="panel__title">{t('sys.pendingTitle')}</h2>
              <span style={{ marginLeft: 'auto' }}>
                <Segmented<PkgFilter>
                  value={filter}
                  onChange={setFilter}
                  label={t('sys.filter')}
                  options={[
                    { value: 'all', label: `${t('sys.f.all')} ${m.pending}` },
                    { value: 'security', label: `${t('sys.f.security')} ${m.security}` },
                  ]}
                />
              </span>
            </div>
            {pkgs.length === 0 ? (
              <EmptyState icon={<Package />} title={t('sys.nonePending')} body={m.listsAt ? t('sys.nonePendingBody', { when: fmt.rel(m.listsAt) }) : ''} />
            ) : (
              <table className="table">
                <thead>
                  <tr>
                    <th>{t('sys.col.pkg')}</th>
                    <th>{t('sys.col.version')}</th>
                    <th>{t('sys.col.origin')}</th>
                  </tr>
                </thead>
                <tbody>
                  {pkgs.map((p) => (
                    <tr key={p.name}>
                      <td>
                        <span className="row" style={{ gap: 'var(--s-2)' }}>
                          <span className="mono">{p.name}</span>
                          {p.security && (
                            <span className="badge" data-status="degraded">
                              {t('sys.securityBadge')}
                            </span>
                          )}
                        </span>
                      </td>
                      <td className="mono" style={{ fontSize: 'var(--text-xs)' }}>
                        {p.from ? (
                          <span className="row" style={{ gap: 'var(--s-1)', flexWrap: 'wrap' }}>
                            <span className="faint">{p.from}</span>
                            <ArrowRight size={12} className="faint" aria-label={t('upd.to')} />
                            <span>{p.to}</span>
                          </span>
                        ) : (
                          <span>
                            {p.to} <span className="faint">· {t('sys.new')}</span>
                          </span>
                        )}
                      </td>
                      <td className="faint">{p.origin}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
            {m.rebootRequired && m.rebootPkgs.length > 0 && (
              <div className="panel__foot faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('sys.rebootPkgs', { list: m.rebootPkgs.join(', ') })}
              </div>
            )}
          </section>
          <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
            <div className="panel__header">
              <h2 className="panel__title">{t('sys.history')}</h2>
              <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('sys.historySub')}
              </span>
            </div>
            {m.history.length === 0 ? (
              <EmptyState icon={<Package />} title={t('sys.noHistory')} body="" />
            ) : (
              <div className="jlist">
                {history.map((r) => (
                  <details key={r.start} className="hrow">
                    <summary>
                      <span className="num hrow__when">{fmt.dateTime(r.start)}</span>
                      <span className="hrow__who">
                        {aptWho(t, r)}
                        {r.requestedBy && <span className="faint"> · {r.requestedBy}</span>}
                      </span>
                      <span className="num faint">{aptCounts(t, r)}</span>
                      {r.error && (
                        <span className="badge" data-status="down">
                          {t('sys.error')}
                        </span>
                      )}
                    </summary>
                    <div className="hrow__body">
                      {r.error && <div style={{ color: 'var(--down)', marginBottom: 'var(--s-2)' }}>{r.error}</div>}
                      <ul className="hrow__pkgs mono">
                        {(r.packages ?? []).map((p) => (
                          <li key={p}>{p}</li>
                        ))}
                      </ul>
                    </div>
                  </details>
                ))}
              </div>
            )}
            {m.history.length > history.length && (
              <div className="panel__foot">
                <button className="btn btn--sm btn--ghost" onClick={() => setMore(true)}>
                  {t('bk.showAll', { n: m.history.length })}
                </button>
              </div>
            )}
          </section>
        </>
      )}
    </div>
  )
}
