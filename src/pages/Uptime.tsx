import {
  Activity,
  Archive,
  ArchiveRestore,
  BellOff,
  ArrowLeft,
  Bot,
  CalendarClock,
  Copy,
  Eye,
  Hand,
  History as HistoryIcon,
  Info,
  MoreHorizontal,
  Pause,
  Pencil,
  Play,
  RefreshCw,
  Trash2,
} from 'lucide-react'
import { useMemo, useState } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Heartbeat, History, Incident, IncidentDiagnosis, Machine, Monitor, Range, Remediation, Service } from '../api/types'
import { HeartbeatBar, LatencyChart } from '../components/charts'
import { DiagnoseButton } from '../components/Diagnose'
import { useCopy, useFeedback } from '../components/feedback'
import { HandsOffNote, useHandsOff } from '../components/HandsOff'
import { useAttention } from '../components/Shell'
import { EmptyState, ErrorState, LiveDot, Menu, PageHeader, Segmented, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Key, type T } from '../i18n'
import { actorName } from '../lib/actor'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'
import { ManagedNote } from './ConfigFile'
import { foldMonitors, monitorLabel } from './MonitorList'

// Prefix invalidation: the lists, ?archived=1 and the detail.
function refreshMonitors() {
  invalidate('/monitors')
  invalidate('/services')
  invalidate('/uptime')
}

export function useMonitorActions(m: Monitor) {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  const fail = (e: unknown) =>
    toast({
      text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'),
      tone: 'error',
    })
  return {
    async archive() {
      const ok = await confirm({
        title: t('archive.monitorTitle', { name: m.name }),
        body: t('archive.monitorBody'),
        action: t('archive.monitorAction'),
      })
      if (!ok) return
      try {
        await api.post<Monitor>(`/monitors/${m.id}/archive`)
      } catch (e) {
        return fail(e)
      }
      refreshMonitors()
      toast({
        text: t('archive.archived', { name: m.name }),
        undo: { action: 'monitor.archive', target: `monitor:${m.id}` },
      })
    },
    async unarchive() {
      try {
        await api.post<Monitor>(`/monitors/${m.id}/unarchive`)
      } catch (e) {
        return fail(e)
      }
      refreshMonitors()
      toast({
        text: t('archive.unarchived', { name: m.name }),
        undo: { action: 'monitor.unarchive', target: `monitor:${m.id}` },
      })
    },
    async pause() {
      const paused = !m.paused
      if (paused) {
        const ok = await confirm({
          title: t('monitor.pauseTitle', { name: m.name }),
          body: t('monitor.pauseBody'),
          action: t('monitor.pause'),
        })
        if (!ok) return
      }
      try {
        await api.post(`/monitors/${m.id}/pause`, { paused })
      } catch (e) {
        return fail(e)
      }
      invalidate('/monitors')
      invalidate('/uptime')
      toast({
        text: paused ? t('monitor.paused', { name: m.name }) : t('monitor.resumed', { name: m.name }),
        undo: { action: 'monitor.pause', target: `monitor:${m.id}` },
      })
    },
    async remove() {
      let all: Monitor[]
      try {
        all = await api.get<Monitor[]>('/monitors?all=1&archived=1')
      } catch (e) {
        return fail(e)
      }
      // Those the configuration file manages keep their parent.
      const dependents = all.filter((d) => d.parentIds?.includes(m.id) && !d.configKey).map((d) => d.name)
      const ok = await confirm({
        title: t('monitor.deleteTitle', { name: m.name }),
        body: dependents.length
          ? `${t('monitor.deleteBody')} ${t('monitor.deleteDependents', { names: dependents.join(', ') })}`
          : t('monitor.deleteBody'),
        action: t('monitor.delete'),
        danger: true,
      })
      if (!ok) return
      try {
        await api.del(`/monitors/${m.id}`)
      } catch (e) {
        return fail(e)
      }
      invalidate('/monitors')
      invalidate('/services')
      navigate('/monitors')
      toast({
        text: t('monitor.deleted', { name: m.name }),
        undo: { action: 'monitor.delete', target: `monitor:${m.id}` },
      })
    },
    async check() {
      try {
        await api.post(`/monitors/${m.id}/check`)
      } catch (e) {
        return fail(e)
      }
      invalidate(`/monitors/${m.id}`)
      invalidate('/monitors')
      toast({ text: t('monitor.checked', { name: m.name }) })
    },
  }
}

export function MonitorDetail({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  const mon = useQuery<Monitor>(`/monitors/${id}`)
  const all = useQuery<Monitor[]>('/monitors')
  const services = useQuery<Service[]>('/services')
  const [range, setRange] = useState<Range>('24h')
  const hist = useQuery<History>(`/monitors/${id}/history?range=${range}`)
  const beats = useQuery<Heartbeat[]>(`/monitors/${id}/heartbeats?limit=90`)
  const incidents = useQuery<Incident[]>(`/incidents?monitorId=${id}`)
  const machines = useQuery<Machine[]>('/machines')
  const m = mon.data
  const actions = useMonitorActions(m ?? ({ id } as Monitor))
  const handsOff = useHandsOff('monitor', id)
  const nameOf = (mid: number) => all.data?.find((x) => x.id === mid)?.name ?? `#${mid}`
  // The containers folded into this check's row in the list, or the check this container folds into.
  const rows = useMemo(() => foldMonitors(all.data ?? [], services.data ?? []), [all.data, services.data])
  const parts = rows.find((r) => r.m.id === id)?.parts ?? []
  const host = rows.find((r) => r.parts.some((p) => p.id === id))?.m
  const machineId = m?.place?.machineId ?? parts.find((p) => p.place?.machineId)?.place?.machineId
  const machine = machines.data?.find((x) => x.id === machineId)

  const back = (
    <Link to="/monitors" className="back-link">
      <ArrowLeft /> {t('nav.monitors')}
    </Link>
  )
  if (mon.error)
    return (
      <div className="page">
        {back}
        <ErrorState error={mon.error} onRetry={mon.reload} />
      </div>
    )
  if (!m)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={240} h={28} />
        <div style={{ height: 12 }} />
        <Skeleton w={420} h={14} />
        <div style={{ height: 24 }} />
        <Skeleton h={260} r={14} />
      </div>
    )

  const typeLabel = t(`type.${m.type}` as Key)
  const from = machines.data?.find((x) => x.id === m.checkFrom)
  // Its machine can't check right now, or left: the last message says why.
  const cannotCheck = !!m.checkFrom && !!m.lastMessage && (m.paused ? !!machines.data && !from : m.status === 'unknown' || beats.data?.at(-1)?.status === 'unknown')
  const problem = m.status === 'down' || m.status === 'degraded'
  const certDays =
    m.certExpiresAt && (m.type === 'http' || m.type === 'tls') ? Math.max(0, Math.round((new Date(m.certExpiresAt).getTime() - Date.now()) / 86400000)) : null
  const domainDays = m.domainExpiresAt && m.type === 'domain' ? Math.max(0, Math.floor((new Date(m.domainExpiresAt).getTime() - Date.now()) / 86400000)) : null
  const lastSignal = (beats.data ?? []).filter((b) => b.status === 'up').reduce<number | null>((a, b) => Math.max(a ?? 0, new Date(b.t).getTime()), null)
  const copy = useCopy()
  const note = (() => {
    switch (m.status) {
      case 'maintenance':
        return t('explain.maintenance')
      case 'paused':
        return t('explain.paused')
      case 'retired':
        return t('explain.retired', { d: fmt.since(m.statusSince) })
      case 'off':
        return t('explain.off', { d: fmt.since(m.statusSince) })
      case 'unknown':
        return cannotCheck ? '' : t('explain.unknown')
      default:
        return ''
    }
  })()

  return (
    <div className="page">
      <PageHeader
        back={back}
        title={monitorLabel(m)}
        sub={
          <span className="figures">
            <span className="state-cell" data-status={m.status}>
              <LiveDot status={m.status} />
              <span className="state-cell__word">
                {t(`status.${m.status}` as Key)}
                {m.status !== 'up' && m.status !== 'unknown' && ` · ${fmt.since(m.statusSince)}`}
              </span>
            </span>
            <span className="mono truncate">{m.type === 'push' ? typeLabel : m.target}</span>
            {machine && (
              <span>
                <Link to={`/infrastructure/machines/${machine.id}`}>{machine.name}</Link>
              </span>
            )}
            {host && (
              <span>
                {t('monitor.partOf')} <Link to={`/monitors/${host.id}`}>{host.name}</Link>
              </span>
            )}
            {m.lastCheck && <span>{t('monitor.lastCheck', { when: fmt.rel(m.lastCheck) })}</span>}
          </span>
        }
        actions={
          isAdmin &&
          (m.archivedAt ? (
            <button className="btn btn--primary" onClick={actions.unarchive}>
              <ArchiveRestore /> {t('archive.unarchive')}
            </button>
          ) : (
            <>
              <DiagnoseButton kind="monitor" id={m.id} name={m.name} />
              {m.type !== 'push' && (
                <button className="btn" onClick={actions.check}>
                  <RefreshCw /> {t('monitor.checkNow')}
                </button>
              )}
              <Link to={`/monitors/${m.id}/edit`} className="btn">
                {m.configKey ? <Eye /> : <Pencil />} {m.configKey ? t('monitor.viewSettings') : t('action.edit')}
              </Link>
              <Menu
                label={t('monitor.menu', { name: m.name })}
                trigger={<MoreHorizontal />}
                items={[
                  ...(m.configKey
                    ? []
                    : [
                        {
                          label: m.paused ? t('monitor.resume') : t('monitor.pause'),
                          icon: m.paused ? <Play /> : <Pause />,
                          onSelect: actions.pause,
                        },
                      ]),
                  {
                    label: t('maint.new'),
                    icon: <CalendarClock />,
                    href: `#/monitors/maintenance?new=1&monitor=${m.id}`,
                  },
                  {
                    label: t(handsOff.mark ? 'handsoff.remove' : 'handsoff.action'),
                    icon: <Hand />,
                    onSelect: handsOff.toggle,
                  },
                  ...(m.configKey
                    ? []
                    : [
                        {
                          label: t('archive.action'),
                          icon: <Archive />,
                          onSelect: actions.archive,
                        },
                      ]),
                  ...(can('destructive') && !m.configKey
                    ? [
                        { separator: true, label: '' },
                        {
                          label: t('monitor.delete'),
                          icon: <Trash2 />,
                          onSelect: actions.remove,
                          danger: true,
                        },
                      ]
                    : []),
                ]}
              />
            </>
          ))
        }
      />

      {m.configKey && <ManagedNote configKey={m.configKey} />}
      <HandsOffNote kind="monitor" id={m.id} />
      {m.archivedAt ? (
        <div className="explain archived-banner" role="status">
          <Archive />
          <div style={{ flex: 1, minWidth: 0 }}>
            <div>{t('archive.banner', { when: fmt.day(m.archivedAt) })}</div>
            <div className="muted" style={{ fontSize: 'var(--text-sm)' }}>
              {t('archive.bannerBody')}
            </div>
          </div>
        </div>
      ) : (
        (problem || note || cannotCheck || m.suppressedBy || m.flapping) && (
          <div className="explain" data-status={m.status}>
            <Info />
            <div>
              {problem && (
                <div className="cell-reason" data-status={m.status} style={{ fontSize: 'var(--text-base)', maxWidth: 'none' }}>
                  {m.lastMessage}
                </div>
              )}
              {cannotCheck && !problem && <div>{m.lastMessage}</div>}
              {note && <div>{note}</div>}
              {m.suppressedBy != null && <div className="muted">{t('explain.suppressed', { parent: nameOf(m.suppressedBy) })}</div>}
              {m.flapping && <div className="muted">{t('explain.flapping')}</div>}
            </div>
          </div>
        )
      )}

      <dl className="figure-row">
        {m.type === 'push' ? (
          <>
            <div>
              <dt>{t('monitor.kpi.lastSignal')}</dt>
              <dd className="num">{fmt.rel(lastSignal)}</dd>
            </div>
            <div>
              <dt>{t('monitor.kpi.nextSignal')}</dt>
              <dd className="num">{lastSignal ? fmt.rel(new Date(lastSignal).getTime() + m.interval * 1000) : '—'}</dd>
            </div>
          </>
        ) : m.type === 'domain' ? null : (
          <div>
            <dt>{t('monitor.kpi.current')}</dt>
            <dd className="num">{m.latencyMs == null ? '—' : fmt.ms(m.latencyMs)}</dd>
          </div>
        )}
        <div>
          <dt>{t('monitor.kpi.uptime24')}</dt>
          <dd className="num">{fmt.pct(m.uptime24h)}</dd>
        </div>
        <div>
          <dt>{t('monitor.kpi.uptime30')}</dt>
          <dd className="num">{fmt.pct(m.uptime30d)}</dd>
        </div>
        {domainDays != null && (
          <div>
            <dt>{t('monitor.kpi.domain')}</dt>
            <dd className="num" data-tone={m.domainWarnDays && domainDays <= m.domainWarnDays ? 'warn' : undefined}>
              {domainDays} {t('unit.days')}
            </dd>
          </div>
        )}
        {certDays != null && (
          <div>
            <dt>{t('monitor.kpi.cert')}</dt>
            <dd className="num" data-tone={m.tlsWarnDays && certDays <= m.tlsWarnDays ? 'warn' : undefined}>
              {certDays} {t('unit.days')}
            </dd>
          </div>
        )}
      </dl>

      <div className="detail-grid">
        <div className="stack" style={{ minWidth: 0 }}>
          {m.type !== 'push' && m.type !== 'domain' && (
            <section className="panel" aria-labelledby="lat-title">
              <div className="panel__header" style={{ flexWrap: 'wrap' }}>
                <h2 className="panel__title" id="lat-title">
                  {t('monitor.latency')}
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
              <div className="panel__body">
                {hist.error ? (
                  <ErrorState error={hist.error} onRetry={hist.reload} />
                ) : !hist.data ? (
                  <Skeleton h={220} r={8} />
                ) : hist.data.points.every((p) => p.latency == null) ? (
                  <EmptyState
                    icon={<Activity />}
                    title={t('monitor.noLatencyTitle')}
                    body={t('monitor.noLatencyBody')}
                  />
                ) : (
                  <LatencyChart points={hist.data.points} range={range} />
                )}
                {hist.data && (
                  <p className="faint" style={{ fontSize: 'var(--text-xs)', marginTop: 8 }}>
                    {t('monitor.resolution', {
                      r: t(`res.${hist.data.resolution}`),
                    })}
                  </p>
                )}
              </div>
            </section>
          )}
          <section className="panel" aria-labelledby="beats-title">
            <div className="panel__header">
              <h2 className="panel__title" id="beats-title">
                {t('monitor.recentChecks')}
              </h2>
              <span className="spacer" />
              <span className="faint num" style={{ fontSize: 'var(--text-xs)' }}>
                {t('monitor.lastN', { n: beats.data?.length ?? 0 })}
              </span>
            </div>
            <div className="panel__body">
              {!beats.data ? (
                <Skeleton h={36} />
              ) : m.type === 'push' ? (
                <HeartbeatBar beats={beats.data} count={beats.data.length} />
              ) : (
                <HeartbeatBar beats={beats.data} large />
              )}
            </div>
          </section>
          {parts.length > 0 && (
            <section className="panel" aria-labelledby="parts-title">
              <div className="panel__header">
                <h2 className="panel__title" id="parts-title">
                  {t('monitor.containers')}
                </h2>
              </div>
              <table className="table table--compact">
                <thead>
                  <tr>
                    <th>{t('monitors.col.name')}</th>
                    <th>{t('monitors.col.state')}</th>
                    <th data-align="end">24 h</th>
                  </tr>
                </thead>
                <tbody>
                  {parts.map((p) => (
                    <tr key={p.id}>
                      <td>
                        <span className="state-cell" data-status={p.status}>
                          <StatusDot status={p.status} />
                          <Link to={`/monitors/${p.id}`} className="mono">
                            {p.target}
                          </Link>
                        </span>
                      </td>
                      <td className="muted">{p.status === 'up' ? t(`status.${p.status}` as Key) : p.lastMessage || t(`status.${p.status}` as Key)}</td>
                      <td className="num">{fmt.pct(p.uptime24h)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </section>
          )}
          <section className="panel" aria-labelledby="inc-title">
            <div className="panel__header">
              <h2 className="panel__title" id="inc-title">
                {t('uptime.incidents')}
              </h2>
            </div>
            {incidents.data?.length === 0 ? <div className="panel__body muted">{t('incidents.noneForMonitor')}</div> : <IncidentList items={incidents.data} />}
          </section>
        </div>
        <aside className="stack">
          <section className="panel" aria-labelledby="cfg-title">
            <div className="panel__header">
              <h2 className="panel__title" id="cfg-title">
                {t('monitor.config')}
              </h2>
            </div>
            <div className="panel__body">
              <dl className="kv">
                <dt>{t('monitor.f.type')}</dt>
                <dd>{typeLabel}</dd>
                {!!m.checkFrom && (
                  <>
                    <dt>{t('monitor.f.checkFrom')}</dt>
                    <dd>{from ? <Link to={`/infrastructure/machines/${from.id}`}>{from.name}</Link> : machines.data ? t('monitor.from.gone') : '…'}</dd>
                  </>
                )}
                <dt>{t('monitor.f.interval')}</dt>
                <dd>{fmt.dur(m.interval * 1000)}</dd>
                {m.type === 'push' && (
                  <>
                    <dt>{t('monitor.f.grace')}</dt>
                    <dd>{fmt.dur((m.grace ?? 300) * 1000)}</dd>
                  </>
                )}
                {m.type !== 'push' && (
                  <>
                    <dt>{t('monitor.f.confirm')}</dt>
                    <dd>
                      {t('monitor.confirmRule', {
                        n: m.retries,
                        s: m.retryInterval,
                      })}
                    </dd>
                  </>
                )}
                {m.type === 'http' && (
                  <>
                    <dt>{t('monitor.f.expected')}</dt>
                    <dd className="num">{m.expectedStatus}</dd>
                    {m.degradedCodes.length > 0 && (
                      <>
                        <dt>{t('monitor.f.degraded')}</dt>
                        <dd className="num">{m.degradedCodes.join(', ')}</dd>
                      </>
                    )}
                    {m.keyword && (
                      <>
                        <dt>{m.keywordMode === 'absent' ? t('monitor.f.keywordAbsent') : t('monitor.f.keyword')}</dt>
                        <dd className="mono">{m.keyword}</dd>
                      </>
                    )}
                    {m.jsonPath && (
                      <>
                        <dt>JSON</dt>
                        <dd className="mono">
                          {m.jsonPath} = {m.jsonExpected}
                        </dd>
                      </>
                    )}
                  </>
                )}
                {m.parentIds.length > 0 && (
                  <>
                    <dt>{t('monitor.f.dependsOn')}</dt>
                    <dd>{m.parentIds.map(nameOf).join(', ')}</dd>
                  </>
                )}
                <dt>{t('monitor.f.alerts')}</dt>
                <dd>{m.notify ? t('common.on') : t('common.off')}</dd>
              </dl>
            </div>
          </section>
          {m.type === 'push' && m.pushUrl && (
            <section className="panel" aria-labelledby="push-title">
              <div className="panel__header">
                <h2 className="panel__title" id="push-title">
                  {t('monitor.pushTitle')}
                </h2>
              </div>
              <div className="panel__body stack" style={{ gap: 8 }}>
                <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
                  {t('monitor.pushBody')}
                </p>
                <div className="code-block code-block--wrap">curl -fsS {m.pushUrl}</div>
                <button className="btn btn--sm" style={{ alignSelf: 'flex-start' }} onClick={() => copy(`curl -fsS ${m.pushUrl}`)}>
                  <Copy /> {t('action.copy')}
                </button>
              </div>
            </section>
          )}
        </aside>
      </div>
    </div>
  )
}

/** The vigilante's diagnosis of an incident: one line, opening to its cause, evidence and action. */
function Diagnosis({ d, ended }: { d: IncidentDiagnosis; ended: boolean }) {
  const { t, fmt } = useI18n()
  const who = t(d.kind === 'follow_up' ? 'incidents.followUp' : 'incidents.diag')
  if (d.state !== 'done')
    return (
      <div className="diag faint">
        <Bot size={14} aria-hidden="true" /> {who}:{' '}
        {d.state === 'pending' ? t('incidents.diagPending') : t('incidents.diagFailed', { error: d.error })}
        {d.retryAt && !ended && ` · ${t('incidents.diagRetry', { time: fmt.time(d.retryAt) })}`}
      </div>
    )
  return (
    <details className="diag">
      <summary>
        <Bot size={14} aria-hidden="true" /> <span className="muted">{who}:</span> {d.summary}
      </summary>
      <dl className="kv kv--text">
        {d.cause && (
          <>
            <dt>{t('incidents.diagCause')}</dt>
            <dd>{d.cause}</dd>
          </>
        )}
        {d.confidence && (
          <>
            <dt>{t('incidents.diagConfidence')}</dt>
            <dd>{t(`incidents.confidence.${d.confidence}` as Key)}</dd>
          </>
        )}
        <DiagList title={t('incidents.diagEvidence')} items={d.evidence} />
        <DiagList title={t('incidents.diagRuledOut')} items={d.ruledOut} />
        <DiagList title={t('incidents.diagLooked')} items={d.looked} />
        {d.recommendation && (
          <>
            <dt>{t('incidents.diagRecommendation')}</dt>
            <dd>{d.recommendation}</dd>
          </>
        )}
        {d.action && (
          <>
            <dt>{t('incidents.diagAction')}</dt>
            <dd>{d.actionId != null ? <Link to="/automation/pilot">{d.action}</Link> : d.action}</dd>
          </>
        )}
      </dl>
      <div className="faint">
        {d.error && `${d.error} · `}
        {d.model} · {fmt.rel(d.at)}
      </div>
    </details>
  )
}

function DiagList({ title, items }: { title: string; items?: string[] }) {
  if (!items?.length) return null
  return (
    <>
      <dt>{title}</dt>
      <dd>
        <ul>
          {items.map((x, k) => (
            <li key={k}>{x}</li>
          ))}
        </ul>
      </dd>
    </>
  )
}

/** The case as text, to paste wherever the person asks for help. */
function caseText(i: Incident, t: T, at: string) {
  const line = (label: string, text: string) => (text ? [`${label}: ${text}`] : [])
  const list = (label: string, items?: string[]) => (items?.length ? [`${label}:`, ...items.map((x) => `- ${x}`)] : [])
  return [
    ...line(t('incidents.caseMonitor'), `${i.monitorName} (${at})`),
    ...line(t('incidents.caseMessage'), i.message),
    ...(i.diagnoses ?? [])
      .filter((d) => d.state === 'done')
      .flatMap((d) => [
        '',
        d.summary,
        ...line(t('incidents.diagCause'), d.cause),
        ...line(t('incidents.diagConfidence'), d.confidence && t(`incidents.confidence.${d.confidence}` as Key)),
        ...list(t('incidents.diagEvidence'), d.evidence),
        ...list(t('incidents.diagRuledOut'), d.ruledOut),
        ...list(t('incidents.diagLooked'), d.looked),
        ...line(t('incidents.diagAction'), d.action),
        ...line(t('incidents.diagRecommendation'), d.recommendation),
      ]),
    ...(i.remediations?.length ? ['', ...list(t('incidents.caseTried'), i.remediations.map((r) => `${triedWhat(r, t)} · ${r.command ? `${r.command.text ? `${r.command.text} · ` : ''}${commandEnd(r.command, t)} · ` : ''}${t(`remediation.${r.outcome}`)}`))] : []),
  ].join('\n')
}

/** Incident kinds the server knows; an unknown one shows nothing rather than its key. */
function duration(i: Incident) {
  return (i.endedAt ? new Date(i.endedAt).getTime() : Date.now()) - new Date(i.startedAt).getTime()
}

function triedWhat(r: Remediation, t: T): string {
  return r.command ? t('remediation.command.what', { machine: r.command.machine }) : r.action
}

function commandEnd(c: NonNullable<Remediation['command']>, t: T) {
  if (c.state === 'done' && c.exitCode != null) return t('remediation.command.done', { code: c.exitCode })
  return t(c.state === 'stopped' || c.state === 'timeout' || c.state === 'running' ? `remediation.command.${c.state}` : 'remediation.command.unknown')
}

/** What the incident left behind: the vigilante's diagnosis and the fixes tried. */
function IncidentTrail({ i }: { i: Incident }) {
  const { t, fmt } = useI18n()
  const copy = useCopy()
  if (!i.diagnoses?.length && !i.remediations?.length) return null
  return (
    <>
      {i.diagnoses?.map((d) => (
        <Diagnosis key={d.kind} d={d} ended={!!i.endedAt} />
      ))}
      {i.remediations && i.remediations.length > 0 && (
        <ul className="remediations">
          {i.remediations.map((r, k) => (
            <li key={k}>
              <StatusDot status={r.outcome === 'resolved' ? 'up' : r.outcome === 'unresolved' ? 'down' : 'pending'} />
              <span>
                {t('remediation.line', {
                  who: actorName(r, t),
                  what: triedWhat(r, t),
                })}
                {r.runId != null && (
                  <>
                    {' · '}
                    <Link to={`/automation/activity/runs/${r.runId}`}>{t('remediation.run')}</Link>
                  </>
                )}
                {r.command?.text && <code className="remediations__command mono">{r.command.text}</code>}
                <span className="faint">
                  {r.command && ` · ${commandEnd(r.command, t)}`}
                  {' '}
                  · {t(`remediation.${r.outcome}`)} · {fmt.rel(r.at)}
                </span>
              </span>
            </li>
          ))}
        </ul>
      )}
      {!i.endedAt && i.diagnoses?.some((d) => d.state === 'done') && (
        <button type="button" className="btn btn--ghost btn--sm diag__copy" onClick={() => copy(caseText(i, t, fmt.dateTime(i.startedAt)))}>
          <Copy size={14} aria-hidden="true" /> {t('incidents.copyCase')}
        </button>
      )}
    </>
  )
}

/**
 * Incidents as a dense table. `monitors` (the visible ones) decides where the name links: a monitor of the list
 * opens its page; anything else (a disk, a machine threshold) belongs to Infrastructure.
 */
export function IncidentList({ items, monitors }: { items?: Incident[]; monitors?: Monitor[] }) {
  const { t, fmt } = useI18n()
  if (!items)
    return (
      <div className="panel__body stack" style={{ gap: 10 }}>
        <Skeleton />
        <Skeleton />
      </div>
    )
  const showMonitor = monitors !== undefined
  const known = new Set((monitors ?? []).map((m) => m.id))
  return (
    <div className={showMonitor ? 'table-wrap' : undefined}>
      <table className="table inc-table">
        <thead>
          <tr>
            <th>{t('monitors.col.state')}</th>
            {showMonitor && <th>{t('incidents.col.what')}</th>}
            <th>{t('incidents.col.reason')}</th>
            <th data-align="end" className="hide-sm">{t('incidents.col.started')}</th>
            <th data-align="end">
              {t('incidents.col.duration')}
            </th>
          </tr>
        </thead>
        <tbody>
          {items.map((i) => {
            const state = i.endedAt ? 'up' : i.status
            return (
              <tr key={i.id} data-status={state}>
                <td>
                  <span className="state-cell" data-status={state}>
                    <StatusDot status={state} />
                    <span className="state-cell__word">{i.endedAt ? t('incidents.resolvedWord') : t(`status.${i.status}` as Key)}</span>
                  </span>
                </td>
                {showMonitor && (
                  <td>
                    <Link to={known.has(i.monitorId) ? `/monitors/${i.monitorId}` : '/infrastructure/machines'} className="cell-name">
                      {i.monitorName}
                    </Link>
                  </td>
                )}
                <td className="inc-table__reason">
                  <span className="cell-reason" data-status={i.endedAt ? undefined : i.status}>
                    {i.message}
                  </span>
                  <span className="faint inc-table__meta">
                    {i.cause !== 'check' && t(`cause.${i.cause}`)}
                    {!i.notified && (
                      <>
                        {i.cause !== 'check' && ' · '}
                        {t('incidents.notNotified')}
                      </>
                    )}
                    {i.escalated && (
                      <>
                        {' '}
                        <span className="badge" data-status="down">
                          {t('incidents.escalated')}
                        </span>
                      </>
                    )}
                    {!i.endedAt && <IncidentMute i={i} />}
                    {!i.endedAt && <DiagnoseButton kind="incident" id={i.id} name={i.monitorName} small />}
                  </span>
                  <IncidentTrail i={i} />
                </td>
                <td className="num hide-sm" title={fmt.dateTime(i.startedAt)}>
                  {fmt.when(i.startedAt)}
                </td>
                <td className="num" title={fmt.dateTime(i.startedAt)}>{fmt.dur(duration(i))}</td>
              </tr>
            )
          })}
        </tbody>
      </table>
    </div>
  )
}

/** Whether people still hear about an open incident, and the menu to acknowledge or silence it. */
function IncidentMute({ i }: { i: Incident }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { toast } = useFeedback()
  const silenced = !!i.silencedUntil && new Date(i.silencedUntil).getTime() > Date.now()
  const run = async (method: 'POST' | 'DELETE', what: 'ack' | 'silence', body?: object) => {
    try {
      await (method === 'POST' ? api.post(`/incidents/${i.id}/${what}`, body ?? {}) : api.del(`/incidents/${i.id}/${what}`))
      invalidate('/incidents')
    } catch (er) {
      toast({ text: er instanceof ApiError ? er.message : String(er), tone: 'error' })
    }
  }
  const silence = (minutes: number) => () => run('POST', 'silence', { minutes })
  return (
    <>
      {i.ackedAt && (
        <span className="badge inc-mute" title={fmt.dateTime(i.ackedAt)}>
          <BellOff aria-hidden="true" /> {t('incidents.acked', { who: i.ackedBy ?? '' })}
        </span>
      )}
      {!i.ackedAt && silenced && (
        <span className="badge inc-mute">
          <BellOff aria-hidden="true" /> {t('incidents.silencedUntil', { time: fmt.time(i.silencedUntil!) })}
        </span>
      )}
      {can('restart') && (
        <Menu
          label={t('incidents.muteMenu', { name: i.monitorName })}
          triggerClass="icon-btn inc-mute__btn"
          trigger={<BellOff aria-hidden="true" />}
          items={[
            i.ackedAt ? { label: t('incidents.unack'), onSelect: () => run('DELETE', 'ack') } : { label: t('incidents.ack'), onSelect: () => run('POST', 'ack') },
            { separator: true, label: '' },
            { label: t('incidents.silenceFor', { d: '1 h' }), onSelect: silence(60) },
            { label: t('incidents.silenceFor', { d: '8 h' }), onSelect: silence(480) },
            { label: t('incidents.silenceFor', { d: '24 h' }), onSelect: silence(1440) },
            ...(silenced ? [{ label: t('incidents.unsilence'), onSelect: silence(0) }] : []),
          ]}
        />
      )}
    </>
  )
}

type IncidentFilter = 'open' | 'resolved' | 'all'

export function Incidents() {
  const { t } = useI18n()
  const { data, error, reload } = useQuery<Incident[]>('/incidents')
  // Archived monitors keep their incidents, which must still link to them.
  const monitors = useQuery<Monitor[]>('/monitors?archived=1')
  const attention = useAttention()
  const open = (data ?? []).filter((i) => !i.endedAt)
  const [filter, setFilter] = useState<IncidentFilter | null>(null)
  // Land on the open ones when there are any; otherwise on the history.
  const f: IncidentFilter = filter ?? (data && open.length === 0 ? 'all' : 'open')
  const shown = (data ?? []).filter((i) => (f === 'open' ? !i.endedAt : f === 'resolved' ? !!i.endedAt : true))
  const chips: [IncidentFilter, Key, number][] = [
    ['open', 'incidents.f.open', open.length],
    ['resolved', 'incidents.f.resolved', (data?.length ?? 0) - open.length],
    ['all', 'incidents.f.all', data?.length ?? 0],
  ]
  return (
    <div className="page">
      <PageHeader
        title={t('uptime.incidents')}
        sub={
          data && (
            <span className="figures">
              {attention && (
                <span data-tone={attention.total > 0 ? 'down' : undefined}>
                  {attention.total > 0 ? t('monitors.fig.attention', { n: attention.total }) : t('incidents.noneOpen')}
                </span>
              )}
              {/* The hub sends at most 200, so a full list may not be all of them. */}
              <span>{t(data.length >= 200 ? 'incidents.fig.latest' : 'incidents.fig.total', { n: data.length })}</span>
            </span>
          )
        }
      />
      {error ? (
        <ErrorState error={error} onRetry={reload} />
      ) : data?.length === 0 ? (
        <EmptyState icon={<HistoryIcon />} title={t('incidents.emptyTitle')} body={t('incidents.emptyBody')} />
      ) : (
        <>
          <div className="toolbar">
            <div className="filter-tabs" role="group" aria-label={t('uptime.filter')}>
              {chips.map(([k, key, n]) => (
                <button key={k} aria-pressed={f === k} onClick={() => setFilter(k)}>
                  {t(key)} <span className="count">{data ? n : ''}</span>
                </button>
              ))}
            </div>
          </div>
          {data && shown.length === 0 ? (
            <EmptyState icon={<HistoryIcon />} title={t('incidents.noneOpen')} body={t('incidents.noneOpenBody')} />
          ) : (
            <IncidentList items={data ? shown : undefined} monitors={monitors.data ?? []} />
          )}
        </>
      )}
    </div>
  )
}
