import { AlertTriangle, Pencil, Plus, Search, Trash2 } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { LearnedSkill, Monitor, Note } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Skeleton } from '../components/ui'
import { useI18n, type T } from '../i18n'
import { NOTE_MAX, noteDraft } from '../lib/noteDraft'
import { Link } from '../lib/router'
import { Block, SectionHead } from './settingsKit'

const parts = (n: Note, t: T): [string, string][] =>
  n.text
    ? []
    : ([
        [t('memory.cause'), n.cause],
        [t('memory.proof'), n.proof && `“${n.proof}”`],
        [t('memory.fix'), n.fix],
        [t('memory.checked'), n.checked],
      ] as [string, string][]).filter(([, v]) => v)

const words = (n: Note, t: T) => n.text || noteDraft([[t('memory.symptom'), n.symptom], ...parts(n, t)])

const message = (x: unknown, t: T) => (x instanceof ApiError && x.message !== x.code ? x.message : t('error.generic.title'))

/** Adds one of yours (no note) or puts your words in place of a note's. */
function NoteForm({ note, onDone }: { note?: Note; onDone: () => void }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const monitors = useQuery<Monitor[]>(note ? null : '/monitors')
  const [monitorId, setMonitorId] = useState('')
  const [text, setText] = useState(note ? words(note, t) : '')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    setBusy(true)
    try {
      await (note ? api.put(`/notes/${note.id}`, { text }) : api.post('/notes', { monitorId: Number(monitorId), text }))
      invalidate('/notes')
      onDone()
      toast({ text: t('memory.saved') })
    } catch (x) {
      setErr(message(x, t))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={save} className="stack" style={{ gap: 'var(--s-4)' }}>
      {!note && (
        <Field label={t('memory.monitor')}>
          {(id) => (
            <select id={id} className="select" value={monitorId} onChange={(e) => setMonitorId(e.target.value)} required>
              <option value="">{t('memory.choose')}</option>
              {monitors.data?.map((m) => (
                <option key={m.id} value={m.id}>
                  {m.name}
                </option>
              ))}
            </select>
          )}
        </Field>
      )}
      <Field label={t('memory.text')} hint={t('memory.textHint')}>
        {(id, h) => <textarea id={id} aria-describedby={h} className="textarea" value={text} onChange={(e) => setText(e.target.value)} maxLength={NOTE_MAX} rows={note ? 7 : 3} required />}
      </Field>
      {err && (
        <div className="callout" data-tone="error" role="alert">
          <AlertTriangle /> {err}
        </div>
      )}
      <div className="row" style={{ flexWrap: 'wrap' }}>
        <span className="spacer" />
        <button type="button" className="btn btn--ghost" onClick={onDone}>
          {t('action.cancel')}
        </button>
        <button className="btn btn--primary" disabled={busy || !text.trim()} aria-busy={busy}>
          {t('action.save')}
        </button>
      </div>
    </form>
  )
}

function NoteRow({ n, editing, onEdit, onDone }: { n: Note; editing: boolean; onEdit: () => void; onDone: () => void }) {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const proposed = n.state === 'proposed'
  const run = async (what: () => Promise<unknown>, done: string) => {
    try {
      await what()
      invalidate('/notes')
      toast({ text: done })
    } catch (x) {
      toast({ text: message(x, t), tone: 'error' })
    }
  }
  const remove = async () => {
    if (!proposed && !(await confirm({ title: t('memory.deleteTitle', { name: n.monitorName }), body: t('memory.deleteBody'), action: t('memory.delete'), danger: true }))) return
    run(() => api.del(`/notes/${n.id}`), t(proposed ? 'memory.discarded' : 'memory.deleted'))
  }
  return (
    <div className="ai-conn">
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>
            <Link to={`/monitors/${n.monitorId}`}>{n.monitorName}</Link>
            {n.state === 'doubtful' && (
              <span className="badge set-tag" data-status="degraded">
                {t('memory.doubtful')}
              </span>
            )}
          </strong>
          <span className="ai-conn__line" style={{ whiteSpace: 'pre-line' }}>
            {n.text || n.symptom}
          </span>
          {parts(n, t).map(([k, v]) => (
            <span key={k} className="ai-conn__line">
              {k}: {v}
            </span>
          ))}
          {n.state === 'doubtful' && <span className="ai-conn__warn">{t('memory.doubtfulWhy')}</span>}
          <span className="ai-conn__line faint">
            {t(n.origin === 'person' ? 'memory.byPerson' : 'memory.byAgent', { when: fmt.when(n.updatedAt) })}
            {' · '}
            {n.usedAt ? t('memory.used', { when: fmt.when(n.usedAt), n: n.uses }) : t('memory.unused')}
            {n.incidentId != null && (
              <>
                {' · '}
                <Link to="/monitors/incidents">{t('memory.incident', { id: n.incidentId })}</Link>
              </>
            )}
          </span>
        </div>
        <div className="ai-conn__actions">
          {proposed && (
            <>
              <button type="button" className="btn btn--sm btn--primary" onClick={() => run(() => api.post(`/notes/${n.id}/accept`), t('memory.accepted'))}>
                {t('memory.accept')}
              </button>
              <button type="button" className="btn btn--sm btn--ghost" onClick={remove}>
                {t('memory.discard')}
              </button>
            </>
          )}
          <button type="button" className="icon-btn" onClick={onEdit} aria-label={t('memory.edit', { name: n.monitorName })} aria-expanded={editing}>
            <Pencil />
          </button>
          {!proposed && (
            <button type="button" className="icon-btn" onClick={remove} aria-label={t('memory.deleteOne', { name: n.monitorName })}>
              <Trash2 />
            </button>
          )}
        </div>
      </div>
      {editing && (
        <div className="ai-conn__form">
          <NoteForm note={n} onDone={onDone} />
        </div>
      )}
    </div>
  )
}

function LearnedRow({ s }: { s: LearnedSkill }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const decide = async (approve: boolean) => {
    try {
      await api.post(`/learned-skills/${encodeURIComponent(s.name)}`, { approve })
      invalidate('/learned-skills')
      invalidate('/skills')
      toast({ text: t(approve ? 'memory.skillApproved' : 'memory.skillDismissed') })
    } catch (x) {
      toast({ text: message(x, t), tone: 'error' })
    }
  }
  return (
    <div className="ai-conn">
      <div className="setting-row">
        <div className="setting-row__text">
          <strong className="mono">{s.name}</strong>
          <span className="ai-conn__line">{t('memory.workedOn', { names: s.monitors.join(', ') })}</span>
          <details>
            <summary>{t('memory.read')}</summary>
            <pre className="mono" style={{ whiteSpace: 'pre-wrap' }}>
              {s.text}
            </pre>
          </details>
        </div>
        <div className="ai-conn__actions">
          <button type="button" className="btn btn--sm btn--primary" onClick={() => decide(true)}>
            {t('memory.approve')}
          </button>
          <button type="button" className="btn btn--sm btn--ghost" onClick={() => decide(false)}>
            {t('memory.dismiss')}
          </button>
        </div>
      </div>
    </div>
  )
}

/** Settings › Memory: what fixed each problem, which the next diagnosis reads. */
export function MemorySection() {
  const { t } = useI18n()
  const notes = useQuery<Note[]>('/notes')
  const learned = useQuery<LearnedSkill[]>('/learned-skills')
  const [editing, setEditing] = useState<number | 'new' | null>(null)
  const [q, setQ] = useState('')
  if (notes.error) return <ErrorState error={notes.error} onRetry={notes.reload} />
  const row = (n: Note) => <NoteRow key={n.id} n={n} editing={editing === n.id} onEdit={() => setEditing(editing === n.id ? null : n.id)} onDone={() => setEditing(null)} />
  const proposed = notes.data?.filter((n) => n.state === 'proposed') ?? []
  const kept = notes.data?.filter((n) => n.state !== 'proposed')
  const wanted = q.trim().toLowerCase()
  const shown = kept?.filter((n) => `${n.monitorName}\n${words(n, t)}`.toLowerCase().includes(wanted))
  return (
    <>
      <SectionHead title={t('settings.memory')} intro={t('memory.intro')} />
      {proposed.length > 0 && (
        <Block title={t('memory.proposed')} hint={t('memory.proposedHint')}>
          {proposed.map(row)}
        </Block>
      )}
      {learned.error && <ErrorState error={learned.error} onRetry={learned.reload} />}
      {!!learned.data?.length && (
        <Block title={t('memory.learned')} hint={t('memory.learnedHint')}>
          {learned.data.map((s) => (
            <LearnedRow key={s.name} s={s} />
          ))}
        </Block>
      )}
      <Block
        title={t('memory.notes')}
        control={
          kept &&
          editing !== 'new' && (
            <button type="button" className="btn btn--sm" onClick={() => setEditing('new')}>
              <Plus /> {t('memory.add')}
            </button>
          )
        }
      >
        {!kept || !shown ? (
          <div className="set-block__body">
            <Skeleton h={48} />
          </div>
        ) : (
          <>
            {editing === 'new' && (
              <div className="ai-conn__form">
                <NoteForm onDone={() => setEditing(null)} />
              </div>
            )}
            {kept.length > 0 && (
              <div className="set-block__body">
                <div className="search-input" style={{ marginLeft: 0 }}>
                  <Search />
                  <input className="input" type="search" placeholder={t('memory.search')} aria-label={t('memory.search')} value={q} onChange={(e) => setQ(e.target.value)} />
                </div>
              </div>
            )}
            {shown.length === 0 && editing !== 'new' && <p className="set-block__body set-empty">{t(kept.length ? 'memory.noMatch' : 'memory.empty')}</p>}
            {shown.map(row)}
          </>
        )}
      </Block>
    </>
  )
}
