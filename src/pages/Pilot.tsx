import { ChevronRight, ExternalLink, Pause, Plane, Play, Send, Undo2 } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { PilotAction, PilotActionState, PilotMode, PilotPolicy, PilotSettingsInput, PilotStatus } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, Segmented, SkeletonRows, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'

/** The pilot's actions that stay as plain rules on the page. runbooks.on_alert is the vigilante's
 * autonomy and thresholds.tune goes to the self-improvement, so neither shows here. */
const RULES = ['services.accept', 'services.classify', 'devices.name', 'updates.patch', 'monitors.archive']

function useSavePilot() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const save = async (patch: PilotSettingsInput, ok?: string) => {
    setBusy(true)
    try {
      setQueryData('/pilot', await api.put<PilotStatus>('/pilot', patch))
      invalidate('/pilot/')
      toast({ text: ok ?? t('pilot.saved') })
      return true
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
      return false
    } finally {
      setBusy(false)
    }
  }
  return { save, busy }
}

const STATE_TONE: Record<PilotActionState, string | undefined> = {
  applying: 'pending',
  verifying: 'pending',
  done: undefined,
  failed: 'down',
  undone: 'paused',
  awaiting: 'maintenance',
  rejected: 'off',
  skipped: 'off',
}

export function PauseButton({ st }: { st: PilotStatus }) {
  const { t } = useI18n()
  const { save, busy } = useSavePilot()
  return (
    <button
      className={`btn ${st.paused ? 'btn--primary' : ''}`}
      onClick={() => save({ paused: !st.paused }, st.paused ? t('pilot.resumedToast') : t('pilot.pausedToast'))}
      disabled={busy}
      aria-busy={busy}
      aria-pressed={st.paused}
    >
      {st.paused ? <Play /> : <Pause />} {st.paused ? t('pilot.resumeShort') : t('pilot.pauseShort')}
    </button>
  )
}

export function PausedNote() {
  const { t } = useI18n()
  return (
    <div className="explain" data-status="maintenance" role="status">
      <Pause />
      <div>{t('pilot.pausedBody')}</div>
    </div>
  )
}

export function Rules({ st }: { st: PilotStatus }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { save, busy } = useSavePilot()
  const modes: PilotMode[] = ['auto', 'ask', 'never']
  const rules = RULES.map((id) => st.policies.find((p) => p.id === id)).filter((p): p is PilotPolicy => !!p)
  return (
    <section className="tgroup" aria-labelledby="pilot-rules">
      <h2 className="tgroup__title pilot-rules__title" id="pilot-rules">
        {t('pilot.rules')} <span className="faint">{t('pilot.rulesSub')}</span>
      </h2>
      <ul className="panel pilot-policies">
        {rules.map((p) => {
          const title = t(`pilot.action.${p.id}` as Key)
          return (
            <li key={p.id} className="pilot-policy">
              <span className="pilot-policy__text">{title}</span>
              <div className="segmented" role="radiogroup" aria-label={t('pilot.modeLabel', { title })} title={p.locked ? (p.lockedReason ?? undefined) : undefined}>
                {modes.map((m) => (
                  <button
                    key={m}
                    type="button"
                    role="radio"
                    aria-checked={p.mode === m}
                    disabled={!isAdmin || busy || (p.locked && m === 'auto')}
                    onClick={() => m !== p.mode && save({ policies: { [p.id]: m } })}
                  >
                    {t(`pilot.mode.${m}`)}
                  </button>
                ))}
              </div>
            </li>
          )
        })}
      </ul>
    </section>
  )
}

type Origin = 'all' | 'agentes' | 'reglas'
const STEPS = [8, 50, 200]

/** What Farranest did on its own, newest first: a line each, opening to the why and «Deshacer». */
export function Journal({ agents }: { agents: Record<string, string> }) {
  const { t } = useI18n()
  const [origin, setOrigin] = useState<Origin>('all')
  const [step, setStep] = useState(0)
  const limit = STEPS[step]
  const params = new URLSearchParams({ limit: String(limit) })
  if (origin !== 'all') params.set('origin', origin)
  const q = useQuery<PilotAction[]>(`/pilot/actions?${params}`)
  return (
    <section className="tgroup" aria-labelledby="pilot-journal">
      <div className="pilot-journal__head">
        <h2 className="tgroup__title" id="pilot-journal">
          {t('pilot.journal')}
        </h2>
        <Segmented<Origin>
          label={t('pilot.origin')}
          value={origin}
          onChange={(v) => {
            setOrigin(v)
            setStep(0)
          }}
          options={[
            { value: 'all', label: t('pilot.origin.all') },
            { value: 'agentes', label: t('pilot.origin.agentes') },
            { value: 'reglas', label: t('pilot.origin.reglas') },
          ]}
        />
      </div>
      <div className="panel">
        {q.error && <ErrorState error={q.error} onRetry={q.reload} />}
        {!q.data && !q.error && <SkeletonRows rows={5} height={44} />}
        {q.data && q.data.length === 0 && <EmptyState icon={<Plane />} title={t('pilot.journalEmpty')} body={t('pilot.journalEmptyBody')} />}
        {q.data && q.data.length > 0 && (
          <ol className="pilot-log">
            {q.data.map((a) => (
              <JournalRow key={a.id} a={a} agents={agents} />
            ))}
          </ol>
        )}
        {q.data && q.data.length >= limit && step < STEPS.length - 1 && (
          <div className="pilot-log__more">
            <button type="button" className="btn btn--sm btn--ghost" onClick={() => setStep(step + 1)}>
              {t('ag.more')}
            </button>
          </div>
        )}
      </div>
    </section>
  )
}

function JournalRow({ a, agents }: { a: PilotAction; agents: Record<string, string> }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { confirm, toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const undo = async () => {
    const ok = await confirm({ title: t('pilot.undoTitle', { title: a.title }), body: t('pilot.undoBody'), action: t('pilot.undo') })
    if (!ok) return
    setBusy(true)
    try {
      await api.post<PilotAction>(`/pilot/actions/${a.id}/undo`)
      invalidate('/pilot')
      toast({ text: t('pilot.undoneToast', { title: a.title }) })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const when = a.verifiedAt ?? a.appliedAt ?? a.createdAt
  const agent = a.source.startsWith('agente:') ? a.source.slice('agente:'.length) : ''
  const by = agent ? (agents[agent] ?? agent) : a.source === 'ai' ? t('pilot.source.ai') : t('pilot.source.rule')
  return (
    <li>
      <details className="pilot-log__item">
        <summary className="pilot-log__row">
          <span className="dot" data-status={STATE_TONE[a.state]} aria-hidden="true" />
          <span className="pilot-log__title">{a.title}</span>
          <span className="pilot-log__meta">
            {a.state !== 'done' && <span data-state={a.state}>{t(`pilot.state.${a.state}`)}</span>}
            <span>{by}</span>
            <time dateTime={when} title={fmt.dateTime(when)}>
              {fmt.rel(when)}
            </time>
          </span>
          <ChevronRight size={16} className="fold__icon faint" aria-hidden="true" />
        </summary>
        <div className="pilot-log__body">
          {a.reason && (
            <p>
              <span className="faint">{t('pilot.why')}: </span>
              {a.reason}
            </p>
          )}
          {(a.result || a.note) && <p className="muted">{[a.result, a.note].filter(Boolean).join(' · ')}</p>}
          {(a.link || a.state === 'awaiting' || (a.undoable && isAdmin)) && (
            <div className="row" style={{ gap: 'var(--s-2)', flexWrap: 'wrap' }}>
              {a.link && (
                <Link to={a.link} className="btn btn--sm btn--ghost">
                  <ExternalLink /> {t('pilot.open')}
                </Link>
              )}
              {a.state === 'awaiting' && (
                <Link to="/" className="btn btn--sm">
                  {t('pilot.review')}
                </Link>
              )}
              {a.undoable && isAdmin && (
                <button className="btn btn--sm" onClick={undo} disabled={busy} aria-busy={busy}>
                  <Undo2 /> {t('pilot.undo')}
                </button>
              )}
            </div>
          )}
        </div>
      </details>
    </li>
  )
}

/** The ntfy summary and the AI's suggestions to the rules, folded: set once, rarely looked at. */
export function PilotSettings({ st }: { st: PilotStatus }) {
  const { t, lang } = useI18n()
  const { isAdmin } = useSession()
  const { confirm, toast } = useFeedback()
  const { save, busy } = useSavePilot()
  const [sending, setSending] = useState(false)
  const [at, setAt] = useState(st.digest.at)
  useEffect(() => setAt(st.digest.at), [st.digest.at])
  const days = useMemo(
    () => Array.from({ length: 7 }, (_, i) => ({ n: i + 1, label: new Date(2024, 0, 1 + i).toLocaleDateString(lang, { weekday: 'long' }) })),
    [lang],
  )
  const send = async () => {
    setSending(true)
    try {
      const r = await api.post<{ sent: boolean }>('/pilot/digest/send?period=day')
      invalidate('/pilot')
      toast({ text: r?.sent === false ? t('pilot.digest.notSent') : t('pilot.digest.sent') })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setSending(false)
    }
  }
  const setExternal = async (v: boolean) => {
    if (v && !(await confirm({ title: t('pilot.ai.externalTitle'), body: t('pilot.ai.externalBody'), action: t('pilot.ai.externalAction'), danger: true }))) return
    save({ allowExternalAI: v })
  }
  const off = !isAdmin || busy
  return (
    <details className="panel fold">
      <summary className="panel__header">
        <h2 className="panel__title row" style={{ gap: 'var(--s-2)' }}>
          <ChevronRight size={16} className="fold__icon" aria-hidden="true" />
          {t('pilot.more')}
        </h2>
      </summary>
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{t('pilot.digest.daily')}</strong>
          <span>{t('pilot.digestIntro')}</span>
        </div>
        <Switch checked={st.digest.daily} disabled={off} onChange={(v) => save({ digest: { daily: v } })} label={t('pilot.digest.daily')} />
      </div>
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{t('pilot.digest.weekly')}</strong>
        </div>
        <Switch checked={st.digest.weekly} disabled={off} onChange={(v) => save({ digest: { weekly: v } })} label={t('pilot.digest.weekly')} />
      </div>
      <div className="setting-row pilot-digest__when">
        <Field label={t('pilot.digest.at')}>
          {(id) => (
            <input id={id} className="input num" type="time" value={at} disabled={off} onChange={(e) => setAt(e.target.value)} onBlur={() => at && at !== st.digest.at && save({ digest: { at } })} />
          )}
        </Field>
        <Field label={t('pilot.digest.weekday')}>
          {(id) => (
            <select id={id} className="select" value={st.digest.weekday} disabled={off || !st.digest.weekly} onChange={(e) => save({ digest: { weekday: Number(e.target.value) } })}>
              {days.map((x) => (
                <option key={x.n} value={x.n}>
                  {x.label}
                </option>
              ))}
            </select>
          )}
        </Field>
        <span className="spacer" />
        {isAdmin && (
          <button className="btn btn--sm" onClick={send} disabled={sending} aria-busy={sending}>
            <Send /> {t('pilot.digest.send')}
          </button>
        )}
      </div>
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{t('pilot.ai.use')}</strong>
          <span>{t('pilot.ai.useHint')}</span>
        </div>
        <Switch checked={st.useAI} disabled={off} onChange={(v) => save({ useAI: v })} label={t('pilot.ai.use')} />
      </div>
      {((st.ai.available && !st.ai.local) || st.allowExternalAI) && (
        <div className="setting-row">
          <div className="setting-row__text">
            <strong>{t('pilot.ai.external')}</strong>
            <span>{t('pilot.ai.externalHint')}</span>
          </div>
          <Switch checked={st.allowExternalAI} disabled={off} onChange={setExternal} label={t('pilot.ai.external')} />
        </div>
      )}
    </details>
  )
}

/** Inicio: what Farranest did on its own today, in two lines. */
export function PilotWidget() {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { save, busy } = useSavePilot()
  const { data } = useQuery<PilotStatus>('/pilot', 60000)
  const today = useQuery<PilotAction[]>(data && !data.paused && data.counts.today > 0 ? '/pilot/actions?limit=3' : null)
  if (!data) return null
  const recent = (today.data ?? []).filter((a) => Date.now() - new Date(a.createdAt).getTime() < 24 * 3600_000).slice(0, 2)
  return (
    <section className="panel pilot-widget" data-paused={data.paused || undefined} aria-labelledby="w-pilot">
      <div className="panel__header">
        <h2 className="panel__title" id="w-pilot">
          <Link to="/agents">{t('nav.agents')}</Link>
        </h2>
        <span className="spacer" />
        <span className="badge" data-status={data.paused ? 'paused' : 'up'}>
          {data.paused ? t('pilot.paused') : t('pilot.active')}
        </span>
      </div>
      <div className="panel__body stack" style={{ gap: 'var(--s-2)' }}>
        {data.paused ? (
          <div className="pilot-widget__paused">
            <Pause size={16} aria-hidden="true" />
            <span style={{ flex: 1 }}>{t('pilot.widget.paused')}</span>
            {isAdmin && (
              <button className="btn btn--sm" onClick={() => save({ paused: false }, t('pilot.resumedToast'))} disabled={busy} aria-busy={busy}>
                <Play /> {t('pilot.widget.resume')}
              </button>
            )}
          </div>
        ) : (
          <p style={{ margin: 0 }}>{data.counts.today ? t('pilot.widget.today', { n: data.counts.today }) : t('pilot.widget.none')}</p>
        )}
        {recent.length > 0 && (
          <ul className="pilot-widget__list">
            {recent.map((a) => (
              <li key={a.id} className="truncate">
                <span className="dot" data-status={STATE_TONE[a.state]} aria-hidden="true" /> {a.title}
              </li>
            ))}
          </ul>
        )}
        {data.counts.awaiting > 0 && (
          <Link to="/" className="faint" style={{ fontSize: 'var(--text-sm)' }}>
            {t('pilot.widget.awaiting', { n: data.counts.awaiting })}
          </Link>
        )}
        {data.counts.failed > 0 && (
          <Link to="/agents" className="faint" style={{ fontSize: 'var(--text-sm)', color: 'var(--down)' }}>
            {t('pilot.widget.failed', { n: data.counts.failed })}
          </Link>
        )}
      </div>
    </section>
  )
}
