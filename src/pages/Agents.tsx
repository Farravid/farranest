import { Fragment, useState, type FormEvent } from 'react'
import { AlertTriangle, ArrowLeft, Bot, ChevronRight, OctagonPause, Power, RotateCcw } from 'lucide-react'
import { act, api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { AgentActivity, AgentActivityCounts, AgentAutonomy, AgentDetail, AgentMode, AgentModel, AgentReasoning, AgentSummary, AgentVersionDetail, AiConnection, PilotStatus } from '../api/types'
import { useFeedback } from '../components/feedback'
import { useDecisions } from '../components/Shell'
import { EmptyState, ErrorState, Field, PageHeader, Segmented, Skeleton } from '../components/ui'
import { useI18n, type Key, type T } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { PausedNote, PauseButton, PilotSettings, Rules } from './Pilot'
import { Figs } from './Tasks'
import { claudeModels } from './AiConnections'

/** What waits for a person each time, whatever its policy says. */
const ALWAYS_ASKS = ['config.edit', 'command.run']

/** What a call ended in, in a word or two: the verdict, or «error». */
function outcome(t: T, e: AgentActivity) {
  const verdict = e.verdict && ['ok', 'review', 'problem', 'proceed', 'wait', 'broken', 'braked'].includes(e.verdict) ? t(`rv.verdict.${e.verdict}` as Key) : e.verdict
  if (e.error) return verdict ? `${verdict} (${t('ag.act.error')})` : t('ag.act.error')
  return verdict
}

/** The row's activity cell: «3 today · last: immich 2.4, wait», or when it last did anything. */
function activityLine(t: T, rel: (iso: string) => string, c: AgentActivityCounts) {
  if (!c.last) return t('ag.act.none')
  const parts: string[] = []
  const last = { subject: c.last.subject, outcome: outcome(t, c.last) }
  if (c.today > 0) parts.push(c.today === 1 ? t('ag.act.today1') : t('ag.act.todayN', { n: c.today }))
  else if (c.week > 0) parts.push(c.week === 1 ? t('ag.act.week1') : t('ag.act.weekN', { n: c.week }))
  parts.push(c.today > 0 || c.week > 0 ? t('ag.act.last', last) : t('ag.act.lastAgo', { ...last, when: rel(c.last.at) }))
  if (c.errors > 0) parts.push(c.errors === 1 ? t('ag.act.err1') : t('ag.act.errN', { n: c.errors }))
  return parts.join(' · ')
}

/** The connection when the AI is on: the default one stays quiet, another one or another model is named. */
function modelCell(t: T, m: AgentModel) {
  if (!m.enabled) return <span className="faint">{t('ag.aiOff')}</span>
  if (!m.connection) return <span className="faint">{t('ag.noConnShort')}</span>
  return m.ownModel ? `${m.connectionName} · ${m.model}` : m.connectionName
}

/** «What it does on its own»: from the agent's own data and the pilot's policy, not from its name. */
function doesCell(t: T, a: AgentSummary, braked: boolean) {
  const d = a.decides
  if (!d) return <span className="faint">{t('ag.card.never')}</span>
  if (d.kind === 'restarts' && braked) return <span data-tone="degraded">{t('ag.card.braked')}</span>
  if (d.kind === 'restarts' && a.acts?.mixed) return t('ag.card.mixed')
  if (d.kind === 'restarts' && d.policy) return t(`ag.card.${d.policy}`)
  if (d.kind === 'applies' && d.policy) return t('ag.does.applies', { how: t(`ag.card.${d.policy}`).toLowerCase() })
  return t(`ag.does.${d.kind}`)
}

function AgentTr({ a, aiOn }: { a: AgentSummary; aiOn: boolean }) {
  const { t, fmt } = useI18n()
  const braked = !!a.acts?.brakedSince
  const errors = a.activity.errors > 0
  return (
    <tr>
      <td className="ax-name">
        <Bot size={16} className="faint" aria-hidden="true" />
        <Link to={`/automation/pilot/${a.id}`} className="truncate">
          {a.title}
        </Link>
        {a.modified && <span className="badge badge--accent">{t('ag.modified')}</span>}
      </td>
      <td className="muted ax-purpose ax-hide-sm">
        {a.purpose}
      </td>
      {aiOn && <td className="ax-nowrap ax-hide-sm">{modelCell(t, a.model)}</td>}
      <td>{doesCell(t, a, braked)}</td>
      <td className="ax-activity ax-hide-sm" data-tone={errors ? 'down' : undefined}>
        {activityLine(t, fmt.rel, a.activity)}
      </td>
    </tr>
  )
}

/** Automation › Pilot: the AI agents and the rules without AI that act on their own. What they did is in Activity. */
export function AgentsPage() {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const q = useQuery<AgentSummary[]>('/agents')
  const pilot = useQuery<PilotStatus>('/pilot')
  const st = pilot.data
  const decisions = useDecisions()
  const aiOn = (q.data ?? []).some((a) => a.model.enabled)
  return (
    <div className="page">
      <PageHeader
        title={t('sub.automation.pilot')}
        sub={
          st ? (
            <Figs
              items={[
                st.paused ? <span data-tone="paused">{t('pilot.paused')}</span> : t('pilot.active'),
                <>
                  <strong className="num">{st.counts.today}</strong> {t('ax.fig.doneToday', { n: st.counts.today })}
                </>,
                decisions > 0 && (
                  <Link to="/">
                    <strong className="num">{decisions}</strong> {t('ax.fig.awaiting', { n: decisions })}
                  </Link>
                ),
                st.counts.failed > 0 && (
                  <span data-tone="down">
                    <strong className="num">{st.counts.failed}</strong> {t('ax.fig.failedWeek', { n: st.counts.failed })}
                  </span>
                ),
                <Link to="/automation/activity">{t('ax.seeActivity')}</Link>,
              ]}
            />
          ) : (
            t('ag.sub')
          )
        }
        actions={isAdmin && st && <PauseButton st={st} />}
      />
      {st?.paused && <PausedNote />}
      <section className="ax-section" aria-labelledby="ag-list">
        <div className="ax-section__head">
          <h2 className="ax-section__title" id="ag-list">
            {t('ag.list')}
          </h2>
          <span className="faint">{t('ax.agentsSub')}</span>
        </div>
        {q.data && q.data.length > 0 && !aiOn && (
          <div className="explain" data-status="off">
            <Power />
            <div>
              {t('ax.aiOff')}{' '}
              {isAdmin && <Link to="/settings/ai">{t('ax.aiOffLink')}</Link>}
            </div>
          </div>
        )}
        {q.error ? (
          <ErrorState error={q.error} onRetry={q.reload} />
        ) : !q.data ? (
          <div className="stack" aria-busy="true">
            {[0, 1, 2, 3].map((i) => (
              <Skeleton key={i} h={24} />
            ))}
          </div>
        ) : q.data.length === 0 ? (
          <div className="panel">
            <EmptyState icon={<Bot />} title={t('ag.emptyTitle')} body={t('ag.emptyBody')} />
          </div>
        ) : (
          <div className="table-wrap">
            <table className="table ax-table ax-table--agents">
              <thead>
                <tr>
                  <th>{t('ax.col.agent')}</th>
                  <th className="ax-hide-sm">{t('ax.col.purpose')}</th>
                  {aiOn && <th className="ax-hide-sm">{t('ag.conn')}</th>}
                  <th>{t('ag.does')}</th>
                  <th className="ax-hide-sm">{t('ax.col.lately')}</th>
                </tr>
              </thead>
              <tbody>
                {q.data.map((a) => (
                  <AgentTr key={a.id} a={a} aiOn={aiOn} />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </section>
      {pilot.error && <ErrorState error={pilot.error} onRetry={pilot.reload} />}
      {!st && !pilot.error && <Skeleton h={200} r={10} />}
      {st && (
        <>
          <Rules st={st} />
          <div className="ax-section">
            <PilotSettings st={st} />
          </div>
        </>
      )}
    </div>
  )
}

/** Line diff of two texts (LCS), as «  », «- » and «+ » lines. */
export function lineDiff(a: string, b: string): string[] {
  const x = a.split('\n')
  const y = b.split('\n')
  if (x.length * y.length > 4_000_000) return [...x.map((l) => '- ' + l), ...y.map((l) => '+ ' + l)]
  const n = x.length
  const m = y.length
  const L: Uint32Array[] = Array.from({ length: n + 1 }, () => new Uint32Array(m + 1))
  for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--) L[i][j] = x[i] === y[j] ? L[i + 1][j + 1] + 1 : Math.max(L[i + 1][j], L[i][j + 1])
  const out: string[] = []
  let i = 0
  let j = 0
  while (i < n && j < m) {
    if (x[i] === y[j]) {
      out.push('  ' + x[i])
      i++
      j++
    } else if (L[i + 1][j] >= L[i][j + 1]) out.push('- ' + x[i++])
    else out.push('+ ' + y[j++])
  }
  while (i < n) out.push('- ' + x[i++])
  while (j < m) out.push('+ ' + y[j++])
  return out
}

function Diff({ lines }: { lines: string[] }) {
  return (
    <pre className="code-block diff">
      {lines.map((l, i) => (
        <span key={i} data-op={l[0] === '+' ? 'add' : l[0] === '-' ? 'del' : undefined}>
          {l}
          {'\n'}
        </span>
      ))}
    </pre>
  )
}

/** Under a call with tools: «3 lookups · asked for: …», opening to each tool and why one was refused. */
function ToolsLine({ e, effects }: { e: AgentActivity; effects: Set<string> }) {
  const { t, fmt } = useI18n()
  const reads = e.tools.filter((u) => !effects.has(u.tool)).length
  const summary = [
    reads ? (reads === 1 ? t('ag.act.reads1') : t('ag.act.readsN', { n: reads })) : '',
    e.action ? t('ag.act.asked', { action: e.action }) : '',
    e.tokens ? t('ag.act.tokens', { n: fmt.int(e.tokens) }) : '',
  ]
    .filter(Boolean)
    .join(' · ')
  if (!summary) return null
  return (
    <details className="arow__more">
      <summary className="truncate">{summary}</summary>
      <ul>
        {e.tools.map((u, i) => (
          <li key={i}>
            <span className="mono">{u.tool}</span>
            {u.note && <span className="faint"> · {u.note}</span>}
          </li>
        ))}
      </ul>
      {e.actionId != null && <Link to="/automation/activity">{t('ag.act.toPilot')}</Link>}
    </details>
  )
}

/** One line of the activity: when, mode, what about (a link to it) and how it ended. Corrections are marked. */
function ActivityRow({ e, modes, effects }: { e: AgentActivity; modes: Record<string, string>; effects: Set<string> }) {
  const { t, fmt } = useI18n()
  const subject = e.link ? (
    <Link to={e.link} className="truncate">
      {e.subject}
    </Link>
  ) : (
    <span className="truncate">{e.subject}</span>
  )
  const detail = e.type === 'call' ? [e.model === 'rules' ? t('ag.byRules') : e.model === 'reused' ? t('ag.reused') : e.model, e.durationMs ? fmt.dur(e.durationMs) : '', e.error].filter(Boolean).join(' · ') : e.by
  return (
    <div className="arow" title={detail}>
      <span className="faint num">{fmt.rel(e.at)}</span>
      <span className="muted truncate">{modes[e.mode] ?? e.mode}</span>
      {subject}
      {e.type === 'correction' ? (
        <span className="badge">{t('ag.correction')}</span>
      ) : (
        <span className="row" style={{ gap: 'var(--s-2)', justifyContent: 'flex-end', minWidth: 0 }}>
          {e.corrected && <span className="faint">{t('ag.corrected')}</span>}
          <span className="truncate" style={e.error ? { color: 'var(--down)' } : undefined}>
            {outcome(t, e)}
          </span>
        </span>
      )}
      {e.type === 'call' && <ToolsLine e={e} effects={effects} />}
    </div>
  )
}

function ModeContract({ m }: { m: AgentMode }) {
  const { t } = useI18n()
  return (
    <details className="pscript">
      <summary>{t('ag.modeContract', { mode: m.title })}</summary>
      <dl className="kv kv--text" style={{ marginTop: 'var(--s-2)' }}>
        <dt>{t('ag.when')}</dt>
        <dd>{m.when}</dd>
        <dt>{t('ag.output')}</dt>
        <dd>{m.output}</dd>
      </dl>
      {(m.tools.length > 0 || m.effects.length > 0) && (
        <p className="faint" style={{ margin: 'var(--s-2) 0', fontSize: 'var(--text-sm)' }}>
          {m.tools.length > 0 && t('ag.modeTools', { list: m.tools.join(', ') })}
          {m.tools.length > 0 && m.effects.length > 0 && <br />}
          {m.effects.length > 0 && t('ag.modeEffects', { list: m.effects.join(', ') })}
        </p>
      )}
      <pre className="code-block" style={{ whiteSpace: 'pre-wrap' }}>
        {m.contract}
      </pre>
    </details>
  )
}

/** The agent's choice: a connection id ('' = the default) and another model on it ('' = the connection's). */
interface ModelDraft {
  connection: string
  model: string
}

function modelDraft(m: AgentModel): ModelDraft {
  return { connection: m.chosen && m.connection ? m.connection : '', model: m.ownModel ? m.model : '' }
}

type Saved = AgentDetail | { approval: { id: number } }

export function AgentDetailPage({ id }: { id: string }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { confirm, toast } = useFeedback()
  const q = useQuery<AgentDetail>(`/agents/${encodeURIComponent(id)}`)
  const conns = useQuery<AiConnection[]>('/settings/ai/connections')
  const [criteria, setCriteria] = useState<string | null>(null)
  const [model, setModel] = useState<ModelDraft | null>(null)
  const [autonomy, setAutonomy] = useState<AgentAutonomy | null>(null)
  const [budget, setBudget] = useState<string | null>(null)
  const [daily, setDaily] = useState<boolean | null>(null)
  const [time, setTime] = useState<string | null>(null)
  const [reasoning, setReasoning] = useState<AgentReasoning | null>(null)
  const [note, setNote] = useState('')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [shown, setShown] = useState<AgentVersionDetail | null>(null)
  const [more, setMore] = useState<AgentActivity[] | null>(null)
  const readOnly = !can('admin')

  const back = (
    <Link to="/automation/pilot" className="back-link">
      <ArrowLeft /> {t('sub.automation.pilot')}
    </Link>
  )
  if (q.error)
    return (
      <div className="page">
        {back}
        <ErrorState error={q.error} onRetry={q.reload} />
      </div>
    )
  const a = q.data
  if (!a)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton h={420} r={14} />
      </div>
    )

  const modes = Object.fromEntries(a.modes.map((m) => [m.id, m.title]))
  const effects = new Set(a.modes.flatMap((m) => m.effects))
  const activity = more ?? a.recent
  const c = criteria ?? a.criteria
  const md = model ?? modelDraft(a.model)
  const acts = a.acts
  // With actions that differ no choice is the current one, so any of them is a change.
  const au = autonomy ?? (acts?.mixed ? null : a.autonomy)
  const autonomyDirty = au !== null && (acts?.mixed || au !== a.autonomy)
  const bu = budget ?? String(a.budget.tokens)
  const buN = Number(bu)
  const budgetOk = bu.trim() !== '' && Number.isInteger(buN) && buN >= 0 && buN <= 1e9
  const once = daily ?? a.schedule.dailyAt !== ''
  const at = time ?? (a.schedule.dailyAt || '06:00')
  const dailyAt = once ? at : ''
  const re = reasoning ?? a.reasoning
  const setM = (p: Partial<ModelDraft>) => setModel({ ...md, ...p })
  const connList = conns.data ?? []
  const def = connList.find((x) => x.default)
  const chosen = connList.find((x) => x.id === md.connection)
  const criteriaDirty = c !== a.criteria
  const base = modelDraft(a.model)
  const modelDirty = md.connection !== base.connection || md.model !== base.model
  const budgetDirty = budgetOk && buN !== a.budget.tokens
  const dirty = criteriaDirty || modelDirty || autonomyDirty || budgetDirty || (dailyAt !== a.schedule.dailyAt && (!once || at !== '')) || re !== a.reasoning

  const refresh = (res: Saved, ok: string) => {
    invalidate('/agents')
    q.reload()
    toast({ text: 'approval' in res ? t('upd.awaitsApproval') : ok })
  }
  const after = (res: Saved, ok: string) => {
    setCriteria(null)
    setModel(null)
    setAutonomy(null)
    setBudget(null)
    setDaily(null)
    setTime(null)
    setReasoning(null)
    setNote('')
    setShown(null)
    refresh(res, ok)
  }
  const actionName = (id: string) => t(`pilot.action.${id}` as Key)
  const fail = (x: unknown) => setErr(x instanceof ApiError ? x.message : String(x))

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    if (!c.trim()) return setErr(t('ag.criteriaEmpty'))
    const body: Record<string, unknown> = { note: note.trim() }
    if (criteriaDirty) body.criteria = c
    if (once && !at) return setErr(t('ag.dailyAtEmpty'))
    if (dailyAt !== a.schedule.dailyAt) body.dailyAt = dailyAt
    if (re !== a.reasoning) body.reasoning = re
    if (budgetDirty) body.budget = buN
    if (modelDirty) body.model = md.connection ? { connection: md.connection, model: md.model.trim() } : null
    if (autonomyDirty && acts) {
      body.autonomy = au
      if (au === 'auto') {
        // A change of configuration and a command always ask, whatever their policy says.
        const alone = acts.actions.filter((x) => !ALWAYS_ASKS.includes(x) && acts.policies[x] !== 'auto')
        const asks = acts.actions.filter((x) => ALWAYS_ASKS.includes(x) && acts.policies[x] === 'never')
        const says = [
          alone.length > 0 && t('ag.autoBody', { actions: alone.map(actionName).join(', ') }),
          asks.length > 0 && t('ag.autoEdits', { action: asks.map(actionName).join(', ') }),
        ].filter(Boolean)
        if (says.length && !(await confirm({ title: t('ag.autoTitle'), body: says.join(' '), action: t('ag.autoAction') }))) return
        body.actions = [...alone, ...asks]
      }
    }
    setBusy(true)
    try {
      after(await api.put<Saved>(`/agents/${a.id}`, body), t('ag.saved'))
    } catch (x) {
      fail(x)
    } finally {
      setBusy(false)
    }
  }
  const release = async () => {
    setErr('')
    try {
      // What is written in the other fields stays: releasing does not save it.
      refresh(await api.put<Saved>(`/agents/${a.id}`, { release: true }), t('ag.released'))
    } catch (x) {
      fail(x)
    }
  }
  const original = async () => {
    if (!(await confirm({ title: t('ag.originalTitle'), body: t('ag.originalBody'), action: t('ag.original') }))) return
    setErr('')
    try {
      after(await api.put<Saved>(`/agents/${a.id}`, { original: true, note: note.trim() }), t('ag.saved'))
    } catch (x) {
      fail(x)
    }
  }
  const restore = async (v: number) => {
    if (!(await confirm({ title: t('ag.restoreTitle', { v }), body: t('ag.restoreBody'), action: t('ag.restore') }))) return
    try {
      after(await act<Saved>(`/agents/${a.id}/versions/${v}/restore`, { note: note.trim() }), t('ag.restored', { v }))
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const show = async (v: number) => {
    if (shown?.version === v) return setShown(null)
    try {
      setShown(await api.get<AgentVersionDetail>(`/agents/${a.id}/versions/${v}`))
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const loadMore = async () => {
    try {
      setMore(await api.get<AgentActivity[]>(`/agents/${a.id}/activity?limit=200`))
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }

  return (
    <div className="page ax-narrow">
      {back}
      <PageHeader title={a.title} sub={a.purpose} />
      {!a.model.enabled && (
        <div className="explain" data-status="off">
          <AlertTriangle />
          <div>
            {t('ag.aiOffBody')} <Link to="/settings/ai">{t('settings.ai')}</Link>
          </div>
        </div>
      )}

      <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
        <div className="panel__header">
          <h2 className="panel__title">{t('ag.activity')}</h2>
        </div>
        {activity.length === 0 ? (
          <div className="panel__body faint" style={{ fontSize: 'var(--text-sm)' }}>
            {t('ag.activityEmpty')}
          </div>
        ) : (
          <div className="jlist">
            {activity.map((e) => (
              <ActivityRow key={`${e.type}${e.id}`} e={e} modes={modes} effects={effects} />
            ))}
          </div>
        )}
        {!more && a.recent.length >= 20 && (
          <div className="panel__body" style={{ paddingTop: 0 }}>
            <button type="button" className="btn btn--sm btn--ghost" onClick={loadMore}>
              {t('ag.more')}
            </button>
          </div>
        )}
      </section>

      <form onSubmit={save}>
        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('ag.model')}</h2>
          </div>
          <div className="panel__body form-grid">
            <Field label={t('ag.conn')}>
              {(fid) => (
                <select id={fid} className="select" value={md.connection} onChange={(e) => setM({ connection: e.target.value, model: '' })} disabled={readOnly}>
                  <option value="">{t('ag.connDefault', { name: def?.name ?? (a.model.chosen ? '—' : a.model.connectionName || '—') })}</option>
                  {connList.map((x) => (
                    <option key={x.id} value={x.id}>
                      {x.name}
                    </option>
                  ))}
                  {md.connection && !chosen && <option value={md.connection}>{a.model.connectionName || md.connection}</option>}
                </select>
              )}
            </Field>
            {chosen && (
              <Field label={t('ai.model')}>
                {(fid) =>
                  chosen.provider === 'claude-code' ? (
                    <select id={fid} className="select" value={md.model} onChange={(e) => setM({ model: e.target.value })} disabled={readOnly}>
                      <option value="">{t('ag.connModelSame', { model: chosen.model })}</option>
                      {[...claudeModels, md.model]
                        .filter((m, i, all) => m && m !== chosen.model && all.indexOf(m) === i)
                        .map((m) => (
                          <option key={m} value={m}>
                            {m}
                          </option>
                        ))}
                    </select>
                  ) : (
                    <input id={fid} className="input mono" value={md.model} placeholder={chosen.model} onChange={(e) => setM({ model: e.target.value })} readOnly={readOnly} />
                  )
                }
              </Field>
            )}
            <p className="faint span-2" style={{ margin: 0, fontSize: 'var(--text-sm)' }}>
              {a.model.connection ? t('ag.effective', { conn: a.model.connectionName, model: a.model.model || '—' }) : t('ag.noConn')}{' '}
              {a.model.provider === 'claude-code' && !a.model.hasKey && `${t('ai.ccNoToken')} `}
              {a.model.noBinary && `${t('ai.ccNoBinary')} `}
              {can('admin') && <Link to="/settings/ai">{t('ag.manageConns')}</Link>}
            </p>
            {/* The chat has a limit per message instead. */}
            {a.id !== 'assistant' && (
              <Field label={t('ag.budget')} className="span-2" hint={t('ag.budgetHint')}>
                {(fid, h) => (
                  <input id={fid} aria-describedby={h} className="input num" type="number" min={0} max={1e9} step={1} value={bu} onChange={(e) => setBudget(e.target.value)} aria-invalid={!budgetOk} readOnly={readOnly} style={{ maxWidth: 200 }} />
                )}
              </Field>
            )}
            <p className="faint span-2" style={{ margin: 0, fontSize: 'var(--text-sm)' }}>
              {a.budget.tokens ? t('ag.spentOf', { n: fmt.int(a.budget.spent), max: fmt.int(a.budget.tokens) }) : t('ag.spent', { n: fmt.int(a.budget.spent) })}{' '}
              {!a.budget.paid && t(a.model.provider === 'claude-code' ? 'ag.notPaidSub' : 'ag.notPaid')}
            </p>
          </div>
        </section>

        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('ag.work')}</h2>
          </div>
          <div className="panel__body stack">
            <div className="field">
              <span className="field__label">{t('ag.workWhen')}</span>
              {a.schedule.canWait ? (
                <>
                  <div className="row" style={{ flexWrap: 'wrap', gap: 'var(--s-3)' }}>
                    <Segmented<'now' | 'daily'>
                      label={t('ag.workWhen')}
                      value={once ? 'daily' : 'now'}
                      onChange={(v) => !readOnly && setDaily(v === 'daily')}
                      options={[
                        { value: 'now', label: t(a.id === 'review' ? 'ag.onlyAsked' : 'ag.rightAway') },
                        { value: 'daily', label: t('ag.onceADay') },
                      ]}
                    />
                    {once && (
                      <input className="input num" type="time" aria-label={t('ag.dailyAt')} value={at} onChange={(e) => setTime(e.target.value)} aria-invalid={!at} readOnly={readOnly} style={{ width: 'auto' }} />
                    )}
                  </div>
                  <span className="field__hint">
                    {t(once ? 'ag.onceADayHint' : a.id === 'review' ? 'ag.onlyAskedHint' : 'ag.rightAwayHint')}
                    {once && dailyAt === a.schedule.dailyAt && a.schedule.next && ` ${t('ag.nextPass', { when: fmt.dateTime(a.schedule.next) })}`}
                  </span>
                </>
              ) : (
                <span className="field__hint">{t('ag.cannotWait')}</span>
              )}
            </div>
            <div className="field">
              <span className="field__label">{t('ag.reasoning')}</span>
              <Segmented<AgentReasoning>
                label={t('ag.reasoning')}
                value={re}
                onChange={(v) => !readOnly && setReasoning(v)}
                options={[
                  { value: '', label: t('ag.reasoning.server') },
                  { value: 'low', label: t('ag.reasoning.low') },
                  { value: 'high', label: t('ag.reasoning.high') },
                ]}
              />
              <span className="field__hint">{t(a.model.provider === 'claude-code' ? 'ag.reasoningClaudeCode' : 'ag.reasoningHint')}</span>
            </div>
          </div>
        </section>

        {acts && (
          <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
            <div className="panel__header">
              <h2 className="panel__title">{t('ag.autonomy')}</h2>
            </div>
            <div className="panel__body stack">
              {acts.brakedSince && (
                <div className="explain" data-status="degraded">
                  <OctagonPause />
                  <div className="row" style={{ justifyContent: 'space-between', flexWrap: 'wrap', gap: 'var(--s-2)', flex: 1 }}>
                    <span>{t('ag.braked', { when: fmt.rel(acts.brakedSince) })}</span>
                    {!readOnly && (
                      <button type="button" className="btn btn--sm" onClick={release} disabled={busy}>
                        {t('ag.release')}
                      </button>
                    )}
                  </div>
                </div>
              )}
              <div className="field">
                {!autonomy && acts.mixed && <span>{t('ag.mixed')}</span>}
                <Segmented<AgentAutonomy | ''>
                  label={t('ag.autonomy')}
                  value={au ?? ''}
                  onChange={(v) => !readOnly && v && setAutonomy(v)}
                  options={[
                    { value: 'never', label: t('ag.autonomy.never') },
                    { value: 'ask', label: t('ag.autonomy.ask') },
                    { value: 'auto', label: t('ag.autonomy.auto') },
                  ]}
                />
                {au && <span className="field__hint">{t(`ag.autonomyHint.${au}`)}</span>}
                <span className="field__hint">{t('ag.autonomyPolicy')}</span>
                <dl className="kv kv--text">
                  {acts.actions.map((x) => (
                    <Fragment key={x}>
                      <dt>{actionName(x)}</dt>
                      <dd>{t(`ag.autonomy.${acts.policies[x] ?? 'ask'}`)}</dd>
                    </Fragment>
                  ))}
                </dl>
              </div>
            </div>
          </section>
        )}

        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('ag.criteria')}</h2>
            {a.modified && <span className="badge badge--accent">{t('ag.modified')}</span>}
          </div>
          <div className="panel__body stack">
            <p className="faint" style={{ margin: 0, fontSize: 'var(--text-sm)' }}>
              {t('ag.promptIntro')}
            </p>
            <Field label={t('ag.criteriaField')} hint={t('ag.criteriaHint')}>
              {(fid, h) => (
                <textarea id={fid} aria-describedby={h} className="input mono tscript" value={c} onChange={(e) => setCriteria(e.target.value)} spellCheck={false} rows={16} readOnly={readOnly} maxLength={32 * 1024} />
              )}
            </Field>
            {c !== a.originalCriteria && (
              <details className="pscript">
                <summary>{t('ag.diff')}</summary>
                <Diff lines={lineDiff(a.originalCriteria, c)} />
              </details>
            )}
            {a.modes.length === 1 ? (
              <ModeContract m={a.modes[0]} />
            ) : (
              <details className="pscript">
                <summary>{t('ag.modesN', { n: a.modes.length })}</summary>
                <div className="stack" style={{ margin: 'var(--s-2) 0 0 var(--s-4)' }}>
                  {a.modes.map((m) => (
                    <ModeContract key={m.id} m={m} />
                  ))}
                </div>
              </details>
            )}
            <details className="pscript">
              <summary>{a.tools.length ? t('ag.toolsN', { n: a.tools.length }) : t('ag.tools')}</summary>
              <p style={{ margin: 'var(--s-2) 0 0', fontSize: 'var(--text-sm)' }}>{a.toolsNote}</p>
              {a.id === 'assistant' && <p className="faint" style={{ margin: 'var(--s-1) 0 0', fontSize: 'var(--text-sm)' }}>{t('ag.toolsChat')}</p>}
              {a.tools.length > 0 && (
                <div className="row" style={{ flexWrap: 'wrap', gap: 'var(--s-1)', marginTop: 'var(--s-2)' }}>
                  {a.tools.map((n) => (
                    <span key={n} className="badge mono">
                      {n}
                    </span>
                  ))}
                </div>
              )}
            </details>
            {!readOnly && (
              <Field label={t('ag.note')} hint={t('ag.noteHint')}>
                {(fid, h) => <input id={fid} aria-describedby={h} className="input" value={note} onChange={(e) => setNote(e.target.value.replace(/[\r\n]/g, ' '))} maxLength={200} />}
              </Field>
            )}
            {err && (
              <div className="field__error" role="alert">
                {err}
              </div>
            )}
            {!readOnly && (
              <div className="row" style={{ justifyContent: 'space-between' }}>
                <button type="button" className="btn btn--ghost" onClick={original} disabled={!a.modified || busy}>
                  <RotateCcw /> {t('ag.original')}
                </button>
                <button type="submit" className="btn btn--primary" disabled={busy || !dirty} aria-busy={busy}>
                  {t('ag.save')}
                </button>
              </div>
            )}
          </div>
        </section>
      </form>

      {a.versions.length === 0 ? (
        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('ag.versionsN', { n: 0 })}</h2>
            <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              {a.version ? t('ag.versionSub', { v: a.version }) : t('ag.originalSub')}
            </span>
          </div>
          <div className="panel__body faint" style={{ fontSize: 'var(--text-sm)' }}>
            {t('ag.noVersions')}
          </div>
        </section>
      ) : (
        <details className="panel fold" style={{ marginBottom: 'var(--s-4)' }}>
          <summary className="panel__header">
            <h2 className="panel__title row" style={{ gap: 'var(--s-2)' }}>
              <ChevronRight size={16} className="fold__icon" aria-hidden="true" />
              {t('ag.versionsN', { n: a.versions.length })}
            </h2>
            <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              {a.version ? t('ag.versionSub', { v: a.version }) : t('ag.originalSub')}
            </span>
          </summary>
          <div className="jlist">
              {a.versions.map((v) => (
                <div key={v.version}>
                  <div className="vrow">
                    <span className="num">{t('ag.version', { v: v.version })}</span>
                    <span className="truncate">
                      <span className="faint">
                        {fmt.dateTime(v.at)} · {v.by}
                      </span>
                      {v.original && <span className="badge" style={{ marginLeft: 'var(--s-2)' }}>{t('ag.isOriginal')}</span>}
                      {v.model && <span className="badge badge--accent" style={{ marginLeft: 'var(--s-2)' }}>{v.model}</span>}
                      {v.budget > 0 && <span className="badge num" style={{ marginLeft: 'var(--s-2)' }}>{t('ag.act.tokens', { n: fmt.int(v.budget) })}</span>}
                      {v.note && <span className="muted"> · {v.note}</span>}
                    </span>
                    <span className="row" style={{ gap: 'var(--s-2)', justifyContent: 'flex-end' }}>
                      <button className="btn btn--sm btn--ghost" onClick={() => show(v.version)} aria-expanded={shown?.version === v.version}>
                        {t('ag.view')}
                      </button>
                      {!readOnly && v.version !== a.version && (
                        <button className="btn btn--sm" onClick={() => restore(v.version)}>
                          {t('ag.restore')}
                        </button>
                      )}
                    </span>
                  </div>
                  {shown?.version === v.version && (
                    <pre className="code-block" style={{ margin: '0 var(--s-4) var(--s-3)', whiteSpace: 'pre-wrap' }}>
                      {`${t('ag.conn')}: ${shown.model ? [shown.model.connectionName || shown.model.connection, shown.model.model].filter(Boolean).join(' · ') : t('ag.connDefaultShort')}${a.id === 'assistant' ? '' : `\n${t('ag.budget')}: ${shown.budget ? fmt.int(shown.budget) : '0'}`}\n\n${shown.criteria}`}
                    </pre>
                  )}
                </div>
              ))}
          </div>
        </details>
      )}
    </div>
  )
}
