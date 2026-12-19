import { useMemo, useState } from 'react'
import { ArrowLeft, ArrowRight, Package } from 'lucide-react'
import { useQuery } from '../api/store'
import type { AptRun, MachinePackages, MachinePackagesDetail, Status } from '../api/types'
import { EmptyState, ErrorState, PageHeader, Segmented, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Key, type T } from '../i18n'
import { Link } from '../lib/router'
import { AgentErrors, JobList, jobTitle } from './Backups'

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

/** The page sub-line: how many machines, and only the counts that ask for something. */
export function SystemFigures() {
  const { t } = useI18n()
  const q = useQuery<MachinePackages[]>('/packages')
  if (!q.data) return null
  const pending = q.data.filter((m) => m.pending > 0).length
  const security = q.data.filter((m) => m.security > 0).length
  const reboot = q.data.filter((m) => m.rebootRequired).length
  const failed = q.data.filter((m) => m.updateJobs.some((j) => j.status === 'down')).length
  return (
    <span className="figures">
      <span>{t('sysx.fig.machines', { n: q.data.length })}</span>
      {failed > 0 && <span data-tone="down">{t('sysx.fig.failed', { n: failed })}</span>}
      {security > 0 && <span data-tone="warn">{t('sysx.fig.security', { n: security })}</span>}
      {reboot > 0 && <span data-tone="warn">{t('sysx.fig.reboot', { n: reboot })}</span>}
      <span>{pending ? t('sysx.fig.pending', { n: pending }) : t('sys.upToDate')}</span>
    </span>
  )
}

export function SystemUpdates() {
  const { t, fmt } = useI18n()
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
    <div className="table-wrap">
      <table className="table sys-table">
        <thead>
          <tr>
            <th>{t('sys.col.machine')}</th>
            <th data-align="end">{t('sys.k.pending')}</th>
            <th className="ctr-hide-sm">{t('sys.col.kernel')}</th>
            <th className="ctr-hide-sm">{t('sys.col.last')}</th>
            <th className="ctr-hide-sm">{t('sys.col.auto')}</th>
          </tr>
        </thead>
        <tbody>
          {q.data.map((m) => {
            const st = machineStatus(m)
            return (
              <tr key={m.machineId}>
                <td>
                  <span className="ctr-name">
                    <StatusDot status={st} />
                    <Link to={`/containers/system/${m.machineId}`} className="cell-name truncate">
                      {m.machineName}
                    </Link>
                    <span className="faint truncate">{m.osVersion}</span>
                  </span>
                </td>
                <td data-align="end" className="sys-pending">
                  {!m.reported ? (
                    <span className="faint">{t('sysx.noReport')}</span>
                  ) : (
                    <>
                      {m.security > 0 && <span className="sys-sec">{t('sys.security', { n: m.security })}</span>}
                      <span className="mono">{m.pending}</span>
                    </>
                  )}
                </td>
                <td className="ctr-hide-sm">
                  {m.reported && (
                    <span className="ctr-version">
                      <span className="mono">
                        {m.rebootRequired ? (
                          <>
                            {m.kernel.running} <ArrowRight size={12} aria-hidden="true" /> <strong>{m.kernel.newest}</strong>
                          </>
                        ) : (
                          m.kernel.running
                        )}
                      </span>
                      {m.rebootRequired && (
                        <span className="badge" data-status="degraded">
                          {t('sys.reboot')}
                        </span>
                      )}
                    </span>
                  )}
                </td>
                <td className="ctr-hide-sm">
                  {m.lastRun ? (
                    <span className="sys-last">
                      {fmt.rel(m.lastRun.start)} <span className="faint">· {aptCounts(t, m.lastRun)}</span>
                    </span>
                  ) : (
                    <span className="faint">{m.reported ? t('sys.noHistory') : ''}</span>
                  )}
                </td>
                <td className="ctr-hide-sm">
                  {m.updateJobs.length === 0 ? (
                    <span className="faint">{m.reported ? t('sys.noAutoJob') : ''}</span>
                  ) : (
                    <span className="sys-jobs">
                      {m.updateJobs.map((j) => (
                        <Link key={j.id} to={`/automation/tasks/${j.id}`} className="srow__job">
                          <StatusDot status={j.status} />
                          <span className="truncate">{jobTitle(j)}</span>
                        </Link>
                      ))}
                    </span>
                  )}
                </td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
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
    <Link to="/containers/system" className="back-link">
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
    <div className="page">
      <PageHeader
        back={back}
        title={m.machineName}
        sub={
          <span className="figures">
            <span>
              {m.osVersion}
              {m.manager ? ` · ${m.manager}` : ''}
            </span>
            {m.reported && (
              <>
                <span>{m.pending ? t(m.pending === 1 ? 'sys.pending1' : 'sys.pending', { n: m.pending }) : t('sys.upToDate')}</span>
                {m.security > 0 && <span data-tone="warn">{t('sys.security', { n: m.security })}</span>}
                {m.rebootRequired && <span data-tone="warn">{t('sys.k.rebootTo', { v: m.kernel.newest })}</span>}
                {m.lastRun && <span>{t('sys.lastChange', { when: fmt.rel(m.lastRun.start) })}</span>}
                {m.listsAt && <span>{t('sys.listsAt', { when: fmt.rel(m.listsAt) })}</span>}
              </>
            )}
          </span>
        }
      />
      {m.errors.length > 0 && <AgentErrors errors={{ [m.machineName]: m.errors }} />}
      {!m.reported ? (
        <div className="panel">
          <EmptyState icon={<Package />} title={t('sys.noReportTitle')} body={t('sys.noReportBody')} />
        </div>
      ) : (
        <>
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
