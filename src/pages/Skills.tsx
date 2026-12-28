import { AlertTriangle, Pencil, Plus } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Skill } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Skeleton, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Block, SectionHead } from './settingsKit'

/** Creates one (no skill) or edits one; saving a built-in one makes a copy of yours. */
function SkillForm({ skill, onDone }: { skill?: Skill; onDone: () => void }) {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  const [text, setText] = useState(skill ? skill.text : t('skills.template'))
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const run = async (what: () => Promise<unknown>, done: string) => {
    setErr('')
    setBusy(true)
    try {
      await what()
      invalidate('/skills')
      onDone()
      toast({ text: done })
    } catch (x) {
      setErr(x instanceof ApiError && x.message !== x.code ? x.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }
  const save = async (e: FormEvent) => {
    e.preventDefault()
    if (skill && !skill.whole && !(await confirm({ title: t('skills.overwriteTitle', { name: skill.name }), body: t('skills.overwriteBody'), action: t('action.save'), danger: true }))) return
    run(() => (skill ? api.put(`/skills/${encodeURIComponent(skill.name)}`, { text }) : api.post('/skills', { text })), t('skills.saved'))
  }
  const remove = async () => {
    if (!skill) return
    const body = !skill.whole ? t('skills.deleteForGood') : skill.replaces ? t('skills.deleteReplaces') : t('skills.deleteBody')
    if (!(await confirm({ title: t('skills.deleteTitle', { name: skill.name }), body, action: t('skills.delete'), danger: true }))) return
    run(() => api.del(`/skills/${encodeURIComponent(skill.name)}`), t('skills.deleted'))
  }
  return (
    <form onSubmit={save} className="stack" style={{ gap: 'var(--s-4)' }}>
      <Field label={t('skills.text')} hint={skill?.origin === 'builtin' ? t('skills.textBuiltin') : t('skills.textHint')}>
        {(id, h) => <textarea id={id} aria-describedby={h} className="input mono tscript" value={text} onChange={(e) => setText(e.target.value)} spellCheck={false} rows={16} required />}
      </Field>
      {err && (
        <div className="callout" data-tone="error" role="alert">
          <AlertTriangle /> {err}
        </div>
      )}
      <div className="row" style={{ flexWrap: 'wrap' }}>
        {skill?.origin === 'own' && (
          <button type="button" className="btn btn--ghost" onClick={remove} disabled={busy}>
            {t('skills.delete')}
          </button>
        )}
        <span className="spacer" />
        <button type="button" className="btn btn--ghost" onClick={onDone}>
          {t('action.cancel')}
        </button>
        <button className="btn btn--primary" disabled={busy || text === skill?.text} aria-busy={busy}>
          {t('action.save')}
        </button>
      </div>
    </form>
  )
}

/** The included ones say what they are for in the reader's language; their text is in English. */
const about: Record<string, Key> = {
  'app-down': 'skills.about.app-down',
  'failed-update': 'skills.about.failed-update',
  'network-dns': 'skills.about.network-dns',
  'overdue-backup': 'skills.about.overdue-backup',
  proxmox: 'skills.about.proxmox',
  proxy: 'skills.about.proxy',
}

function SkillRow({ s, editing, onEdit, onDone }: { s: Skill; editing: boolean; onEdit: () => void; onDone: () => void }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const toggle = async (enabled: boolean) => {
    try {
      await api.put(`/skills/${encodeURIComponent(s.name)}/enabled`, { enabled })
      invalidate('/skills')
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const description = s.origin === 'builtin' && about[s.name] ? t(about[s.name]) : s.description
  return (
    <div className="ai-conn">
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>
            <span className="mono">{s.name}</span>
            {s.origin === 'own' && s.name.startsWith('learned-') && <span className="badge badge--accent set-tag">{t('skills.learned')}</span>}
            {s.replaces && <span className="badge badge--accent set-tag">{t('skills.replaces')}</span>}
          </strong>
          {description && <span className="ai-conn__line">{description}</span>}
          {s.error && (
            <span className="ai-conn__warn">
              {t('skills.unused')} {s.error}
            </span>
          )}
        </div>
        <div className="ai-conn__actions">
          {!s.error && <Switch checked={s.enabled} onChange={toggle} label={t('skills.use', { name: s.name })} />}
          <button type="button" className="icon-btn" onClick={onEdit} aria-label={t('skills.edit', { name: s.name })} aria-expanded={editing}>
            <Pencil />
          </button>
        </div>
      </div>
      {editing && (
        <div className="ai-conn__form">
          <SkillForm skill={s} onDone={onDone} />
        </div>
      )}
    </div>
  )
}

/** Settings › Skills: what the assistants read before fixing something. */
export function SkillsSection() {
  const { t } = useI18n()
  const q = useQuery<Skill[]>('/skills')
  const [editing, setEditing] = useState<string | null>(null)
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  const row = (s: Skill) => {
    const key = `${s.origin}/${s.name}`
    return <SkillRow key={key} s={s} editing={editing === key} onEdit={() => setEditing(editing === key ? null : key)} onDone={() => setEditing(null)} />
  }
  const own = q.data?.filter((s) => s.origin === 'own')
  return (
    <>
      <SectionHead title={t('settings.skills')} intro={t('skills.intro')} />
      <Block
        title={t('skills.own')}
        control={
          own &&
          editing !== 'new' && (
            <button type="button" className="btn btn--sm" onClick={() => setEditing('new')}>
              <Plus /> {t('skills.add')}
            </button>
          )
        }
      >
        {!own ? (
          <div className="set-block__body">
            <Skeleton h={48} />
          </div>
        ) : (
          <>
            {editing === 'new' && (
              <div className="ai-conn__form">
                <SkillForm onDone={() => setEditing(null)} />
              </div>
            )}
            {own.length === 0 && editing !== 'new' && <p className="set-block__body set-empty">{t('skills.empty')}</p>}
            {own.map(row)}
          </>
        )}
      </Block>
      <Block title={t('skills.builtin')} hint={t('skills.builtinHint')}>
        {q.data ? (
          q.data.filter((s) => s.origin === 'builtin').map(row)
        ) : (
          <div className="set-block__body">
            <Skeleton h={48} />
          </div>
        )}
      </Block>
    </>
  )
}
