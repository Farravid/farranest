import { ArrowLeft } from 'lucide-react'
import { useEffect } from 'react'
import { onLiveEvent, useQuery } from '../api/store'
import type { Run, RunStatus, Status, StepStatus } from '../api/types'
import { ErrorState, PageHeader, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link } from '../lib/router'

// The runbook «reiniciar» (internal/runbooks): who runs it is Farranest (the pilot,
// the vigilante) or a key through MCP. Its runs show in Agentes and each one
// here; there is no page of runbooks since 4 Dec 2026.

const RUN_STATUS: Record<RunStatus, Status> = { running: 'pending', succeeded: 'up', failed: 'down' }
const STEP_STATUS: Record<StepStatus, Status> = { pending: 'unknown', running: 'pending', ok: 'up', failed: 'down', skipped: 'paused' }

function RunBadge({ run }: { run: Run }) {
  const { t } = useI18n()
  return (
    <span className="badge" data-status={RUN_STATUS[run.status]}>
      <span className="dot" data-status={RUN_STATUS[run.status]} aria-hidden="true" />
      {run.dryRun ? t('runbook.dry') + ' · ' : ''}
      {t(`run.${run.status}` as Key)}
    </span>
  )
}

/** Who launched a run, as a person reads it: Farranest itself (pilot, updates), a key by its name, or a user. */
function who(r: Run, t: (k: Key) => string) {
  if (r.actorKind === 'system') return t('runbooks.byFarranest')
  return r.actor.replace(/^key:/, '')
}

/** The latest restarts, in Agentes. */
export function RecentRuns() {
  const { t, fmt } = useI18n()
  const recent = useQuery<Run[]>('/runbooks/runs?limit=8')
  useEffect(() => onLiveEvent((type) => type === 'runbook' && recent.reload()), [recent.reload])

  return (
    <section className="tgroup" aria-labelledby="rb-recent">
      <h2 className="tgroup__title" id="rb-recent">{t('runbooks.recent')}</h2>
      <div className="panel">
        {recent.error ? (
          <ErrorState error={recent.error} onRetry={recent.reload} />
        ) : !recent.data ? (
          <div className="panel__body stack">
            <Skeleton />
            <Skeleton />
          </div>
        ) : recent.data.length === 0 ? (
          <p className="panel__body muted">{t('runbooks.recentEmptyBody')}</p>
        ) : (
          <ul className="events rb-runs">
            {recent.data.map((r) => (
              <li key={r.id}>
                <StatusDot status={RUN_STATUS[r.status]} />
                <Link to={`/runbooks/runs/${r.id}`} className="truncate" style={{ color: 'var(--text)' }}>
                  {r.runbookName}
                </Link>
                <span className="faint truncate">
                  {r.dryRun ? `${t('runbook.dry')} · ` : r.status === 'failed' ? `${t('run.failed')} · ` : ''}
                  {who(r, t)}
                  {r.incidentId != null && ` · ${t('runbook.forIncident', { id: r.incidentId })}`}
                </span>
                <span className="faint num">{fmt.rel(r.startedAt)}</span>
              </li>
            ))}
          </ul>
        )}
      </div>
    </section>
  )
}

export function RunDetail({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const q = useQuery<Run>(`/runbooks/runs/${id}`)
  const r = q.data
  // Steps advance quickly; refresh on «runbook» events and, while running, every 1.5 s too.
  useEffect(() => onLiveEvent((type) => type === 'runbook' && q.reload()), [q.reload])
  useEffect(() => {
    if (r?.status !== 'running') return
    const h = window.setInterval(() => q.reload(), 1500)
    return () => window.clearInterval(h)
  }, [r?.status])

  const back = (
    <Link to="/agents" className="back-link">
      <ArrowLeft /> {t('nav.agents')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  if (!r)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={260} h={28} />
        <div style={{ height: 20 }} />
        <Skeleton h={240} r={14} />
      </div>
    )
  const took = r.endedAt ? fmt.dur(new Date(r.endedAt).getTime() - new Date(r.startedAt).getTime()) : null
  return (
    <div className="page" style={{ maxWidth: 960 }}>
      <PageHeader
        back={back}
        title={t('run.title', { name: r.runbookName })}
        sub={
          <span className="row" style={{ flexWrap: 'wrap' }}>
            <RunBadge run={r} />
            <span className="faint">
              {t('runbook.runBy', { who: r.actor.replace(/^key:/, '') })}
              {r.actorKind === 'apikey' && ` (${t('audit.viaKey')})`} · {fmt.dateTime(r.startedAt)}
              {took && ` · ${t('run.took', { d: took })}`}
            </span>
            {r.incidentId != null && (
              <Link to="/uptime/incidents" className="faint">
                {t('runbook.forIncident', { id: r.incidentId })}
              </Link>
            )}
          </span>
        }
      />
      <section className="panel" aria-labelledby="timeline-title">
        <div className="panel__header">
          <h2 className="panel__title" id="timeline-title">
            {r.dryRun ? t('run.dryTimeline') : t('run.timeline')}
          </h2>
        </div>
        <ol className="rb-timeline" aria-live="polite">
          {r.steps.map((s) => {
            const st = STEP_STATUS[s.status]
            const dur = s.startedAt && s.endedAt ? fmt.dur(new Date(s.endedAt).getTime() - new Date(s.startedAt).getTime()) : null
            return (
              <li key={s.index} data-status={s.status}>
                <span className="rb-timeline__dot">
                  <StatusDot status={st} />
                </span>
                <div style={{ minWidth: 0, flex: 1 }}>
                  <div className="row" style={{ flexWrap: 'wrap' }}>
                    <span className="num faint">{s.index + 1}.</span>
                    <span style={{ fontWeight: 500 }}>{s.summary}</span>
                    <span className="badge">{t(`step.${s.status}` as Key)}</span>
                  </div>
                  {s.message && <div className={s.status === 'failed' ? '' : 'muted'} style={{ fontSize: 'var(--text-sm)', color: s.status === 'failed' ? 'var(--down)' : undefined }}>{s.message}</div>}
                </div>
                <span className="faint num" style={{ fontSize: 'var(--text-xs)' }}>
                  {dur ?? (s.startedAt ? fmt.time(s.startedAt, true) : '')}
                </span>
              </li>
            )
          })}
        </ol>
      </section>
    </div>
  )
}
