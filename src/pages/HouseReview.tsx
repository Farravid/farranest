import { AlertTriangle, Check, ChevronRight, RotateCw, SearchCheck, Sparkles } from 'lucide-react'
import { useEffect, useState, type ReactNode } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { HouseFinding, HouseReviewState } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, PageHeader, Skeleton } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'

// Automation › House review: what is not a failure yet, found by Farranest once
// a day and judged by the agent `review`.

const AGENT = '/automation/pilot/review'

export function HouseReviewPage() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const [poll, setPoll] = useState<number | undefined>()
  const q = useQuery<HouseReviewState>('/house-review', poll)
  const [busy, setBusy] = useState(false)
  const s = q.data
  // No live event announces the review.
  useEffect(() => setPoll(s?.running ? 5000 : undefined), [s?.running])

  const act = async (call: () => Promise<unknown>, done?: string) => {
    setBusy(true)
    try {
      await call()
      invalidate('/house-review')
      if (done) toast({ text: done })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }

  const header = (
    <PageHeader
      title={t('sub.automation.review')}
      sub={t('hr.sub')}
      actions={
        isAdmin &&
        s?.ai && (
          <button className="btn btn--primary" onClick={() => act(() => api.post('/house-review/run'), t('hr.started'))} disabled={busy || s.running} aria-busy={s.running}>
            <RotateCw /> {t(s.running ? 'hr.running' : 'hr.now')}
          </button>
        )
      }
    />
  )
  if (q.error)
    return (
      <div className="page">
        {header}
        <ErrorState error={q.error} onRetry={q.reload} />
      </div>
    )
  if (!s)
    return (
      <div className="page" aria-busy="true">
        {header}
        <Skeleton h={40} />
        <div style={{ height: 16 }} />
        <Skeleton h={320} r={12} />
      </div>
    )

  const look = s.findings.filter((f) => !f.knownAt && f.verdict !== 'aside')
  const aside = s.findings.filter((f) => !f.knownAt && f.verdict === 'aside')
  const known = s.findings.filter((f) => f.knownAt)
  const last = s.last
  const unread = last?.unread ?? []
  const know = (f: HouseFinding, on: boolean) => act(() => (on ? api.post(`/house-review/findings/${f.id}/known`) : api.del(`/house-review/findings/${f.id}/known`)))

  return (
    <div className="page stack">
      {header}
      {!s.ai && (
        <div className="callout">
          <Sparkles aria-hidden="true" />
          <span>
            {t('hr.noModel')} {isAdmin && <Link to={AGENT}>{t('hr.chooseModel')}</Link>}
          </span>
        </div>
      )}
      <p className="hr-status">
        <span>{last ? t('hr.last', { when: fmt.rel(last.at), machines: fmt.int(last.machines), containers: fmt.int(last.containers) }) : t('hr.never')}</span>
        {s.ai && (
          <span>
            {s.next ? t('hr.next', { when: fmt.dateTime(s.next) }) : t('hr.onlyAsked')} {isAdmin && <Link to={AGENT}>{t('hr.settings')}</Link>}
          </span>
        )}
        {last?.model && <span>{last.tokens > 0 ? t('hr.modelTokens', { model: last.model, n: fmt.int(last.tokens) }) : last.model}</span>}
      </p>
      {last?.error && <Warn tone="error">{t('hr.error', { error: last.error })}</Warn>}
      {!!last && !last.error && last.failed > 0 && <Warn tone="warn">{t('hr.failed', { n: last.failed, total: last.parts })}</Warn>}

      <section className="panel">
        <div className="panel__header">
          <h2 className="panel__title">{t('hr.look')}</h2>
          {look.length > 0 && <span className="muted num">{look.length}</span>}
        </div>
        {look.length > 0 ? (
          <ul className="hr-list">
            {look.map((f) => (
              <Finding key={f.id} f={f} button={isAdmin && <KnowButton on={() => know(f, true)} busy={busy} />} />
            ))}
          </ul>
        ) : last && (last.error || last.failed > 0 || unread.length > 0) ? (
          <EmptyState icon={<SearchCheck />} title={t('hr.partial')} body={t('hr.partialBody')} />
        ) : last ? (
          <EmptyState icon={<Check />} title={t('hr.fine')} body={t('hr.fineBody')} />
        ) : (
          <EmptyState icon={<SearchCheck />} title={t('hr.nothing')} body={t('hr.nothingBody')} />
        )}
      </section>

      {unread.length > 0 && (
        <section className="panel">
          <div className="panel__header">
            <h2 className="panel__title">{t('hr.unread')}</h2>
          </div>
          <p className="hr-foldsub">{t('hr.unreadSub')}</p>
          <ul className="hr-list">
            {unread.map((u, i) => (
              <li key={i} className="hr-item">
                <div className="hr-item__main">
                  <div className="hr-item__head">
                    {(u.machine || u.names.length > 0) && <strong>{[u.machine, u.names.join(', ')].filter(Boolean).join(' · ')}</strong>}
                    {u.kinds.length ? (
                      u.kinds.map((k) => (
                        <span key={k} className="badge">
                          {t(`hr.kind.${k}` as Key)}
                        </span>
                      ))
                    ) : (
                      <span className="badge">{t('hr.unreadAll')}</span>
                    )}
                  </div>
                  <p>{u.why}</p>
                </div>
              </li>
            ))}
          </ul>
        </section>
      )}

      <Fold title={t('hr.aside')} sub={t('hr.asideSub')} items={aside}>
        {(f) => <Finding key={f.id} f={f} button={isAdmin && <KnowButton on={() => know(f, true)} busy={busy} />} />}
      </Fold>
      <Fold title={t('hr.known')} sub={t('hr.knownSub')} items={known}>
        {(f) => (
          <Finding
            key={f.id}
            f={f}
            button={
              isAdmin && (
                <button className="btn btn--sm" onClick={() => know(f, false)} disabled={busy}>
                  {t('hr.unknow')}
                </button>
              )
            }
          />
        )}
      </Fold>
      <Fold title={t('hr.ended')} items={s.ended}>
        {(f) => <Finding key={f.id} f={f} />}
      </Fold>
    </div>
  )
}

function Warn({ tone, children }: { tone: 'warn' | 'error'; children: ReactNode }) {
  return (
    <div className="callout" data-tone={tone}>
      <AlertTriangle aria-hidden="true" />
      <span>{children}</span>
    </div>
  )
}

function KnowButton({ on, busy }: { on: () => void; busy: boolean }) {
  const { t } = useI18n()
  return (
    <button className="btn btn--sm" onClick={on} disabled={busy} title={t('hr.knowHint')}>
      {t('hr.know')}
    </button>
  )
}

function Fold({ title, sub, items, children }: { title: string; sub?: string; items: HouseFinding[]; children: (f: HouseFinding) => ReactNode }) {
  if (!items.length) return null
  return (
    <details className="panel fold">
      <summary className="panel__header">
        <h2 className="panel__title row">
          <ChevronRight size={16} className="fold__icon" aria-hidden="true" />
          {title}
        </h2>
        <span className="muted num">{items.length}</span>
      </summary>
      {sub && <p className="hr-foldsub">{sub}</p>}
      <ul className="hr-list">{items.map(children)}</ul>
    </details>
  )
}

function Finding({ f, button }: { f: HouseFinding; button?: ReactNode }) {
  const { t, fmt } = useI18n()
  return (
    <li className="hr-item">
      <div className="hr-item__main">
        <div className="hr-item__head">
          <strong>{f.link ? <Link to={f.link}>{f.title}</Link> : f.title}</strong>
          <span className="badge">{t(`hr.kind.${f.kind}` as Key)}</span>
          {f.level > 1 && !f.endedAt && (
            <span className="badge" data-status="degraded">
              {t('hr.soon')}
            </span>
          )}
        </div>
        <p>{f.detail}</p>
        {f.why && <p>{f.why}</p>}
        {f.todo && !f.endedAt && (
          <p>
            <b>{t('hr.todo')}</b> {f.todo}
          </p>
        )}
        {f.needsScope && <p className="muted">{t('hr.needsLogs')}</p>}
        {f.proof && <pre className="code-block code-block--wrap">{f.proof}</pre>}
        {f.action && (
          <p>
            <b>{t('hr.action')}</b> {f.actionId ? <Link to="/automation/activity">{f.action}</Link> : f.action}
          </p>
        )}
        <span className="hr-item__when">
          {t('hr.since', { when: fmt.rel(f.firstSeen) })}
          {f.knownAt && ` · ${t('hr.knownBy', { who: f.knownBy ?? '', when: fmt.rel(f.knownAt) })}`}
          {f.endedAt && ` · ${t('hr.gone', { when: fmt.rel(f.endedAt) })}`}
        </span>
      </div>
      {button}
    </li>
  )
}
