import { AlertTriangle, ChevronRight, Loader2, Pencil, Plus, PlugZap } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { AgentSummary, OutsideDefinition, OutsideServer, OutsideServers, OutsideTool } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Skeleton } from '../components/ui'
import { useI18n, type Key, type T } from '../i18n'
import { parseHeaders, plain } from '../lib/outside'
import { Block } from './settingsKit'

const LIST = '/settings/ai/outside'

const said = (t: T, x: unknown) => (x instanceof ApiError && x.message !== x.code ? x.message : t('error.generic.title'))

function ServerForm({ s, onDone, onDelete }: { s?: OutsideServer; onDone: () => void; onDelete?: () => void }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [name, setName] = useState(s?.name ?? '')
  const [url, setUrl] = useState(s?.url ?? '')
  const [token, setToken] = useState('')
  const [headers, setHeaders] = useState('')
  const [forget, setForget] = useState(false)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const saved = !!s && (s.hasToken || s.headers.length > 0)
  const moved = saved && url.trim() !== s.url

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    const parsed = parseHeaders(headers)
    if (!parsed) return setErr(t('outside.headersBad'))
    // What is left out keeps its saved value.
    const body: Record<string, unknown> = { name: name.trim(), url: url.trim() }
    if (token || forget) body.token = token
    if (headers.trim() || forget) body.headers = parsed
    setBusy(true)
    try {
      const v = s ? await api.put<OutsideServer>(`${LIST}/${s.id}`, body) : await api.post<OutsideServer>(LIST, body)
      invalidate(LIST)
      onDone()
      toast(v.error ? { text: t('outside.savedNoAnswer', { error: v.error }), tone: 'error' } : { text: t('outside.saved', { name: v.name }) })
    } catch (x) {
      setErr(said(t, x))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={save} className="ai-conn__form stack" style={{ gap: 'var(--s-4)' }}>
      <div className="form-grid">
        <Field label={t('outside.name')} hint={t('outside.nameHint')}>
          {(id, h) => <input id={id} aria-describedby={h} className="input" value={name} onChange={(e) => setName(e.target.value)} required maxLength={60} />}
        </Field>
        <Field label={t('outside.url')} className="span-2" hint={t('outside.urlHint')}>
          {(id, h) => <input id={id} aria-describedby={h} type="url" className="input mono" value={url} placeholder="https://search.example.com/mcp" onChange={(e) => setUrl(e.target.value)} required />}
        </Field>
        <Field label={t('outside.token')} className="span-2" hint={s?.hasToken && !moved ? t('outside.tokenKeep') : t('outside.tokenHint')}>
          {(id, h) => <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" value={token} onChange={(e) => setToken(e.target.value)} />}
        </Field>
        <Field label={t('outside.headers')} className="span-2" hint={s?.headers.length && !moved ? t('outside.headersKeep', { names: s.headers.join(', ') }) : t('outside.headersHint')}>
          {(id, h) => <textarea id={id} aria-describedby={h} rows={2} autoComplete="off" spellCheck={false} className="input mono" value={headers} placeholder="X-Api-Key: …" onChange={(e) => setHeaders(e.target.value)} />}
        </Field>
        {saved && (
          <label className="row span-2" style={{ gap: 'var(--s-2)', fontSize: 'var(--text-sm)' }}>
            <input type="checkbox" checked={forget} onChange={(e) => setForget(e.target.checked)} />
            {t('outside.forget')}
          </label>
        )}
      </div>
      {moved && (
        <div className="callout" data-tone="warn">
          <AlertTriangle /> {t('outside.moved')}
        </div>
      )}
      {err && (
        <div className="callout" data-tone="error" role="alert">
          <AlertTriangle /> {err}
        </div>
      )}
      <div className="row" style={{ flexWrap: 'wrap' }}>
        {onDelete && (
          <button type="button" className="btn btn--ghost" onClick={onDelete}>
            {t('outside.delete')}
          </button>
        )}
        <span className="spacer" />
        <button type="button" className="btn btn--ghost" onClick={onDone}>
          {t('action.cancel')}
        </button>
        <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
          {busy ? t('ai.testing') : s ? t('action.save') : t('outside.add')}
        </button>
      </div>
    </form>
  )
}

const FIELDS: { key: Key; of: (d: OutsideDefinition, t: T) => string; code?: boolean }[] = [
  { key: 'outside.f.title', of: (d) => plain(d.title) },
  { key: 'outside.f.description', of: (d) => plain(d.description) },
  { key: 'outside.f.effect', of: (d, t) => t(d.readOnly ? 'outside.reads' : 'outside.changes') },
  { key: 'outside.f.schema', of: (d) => plain(JSON.stringify(d.schema ?? {}, null, 2)), code: true },
]

/** What the agents will read of the tool, as its server wrote it. With was, what changed since. */
function Definition({ now, was }: { now: OutsideDefinition; was?: OutsideDefinition }) {
  const { t } = useI18n()
  return (
    <dl className="outside-def">
      {FIELDS.map((f) => {
        const text = f.of(now, t)
        const before = was && f.of(was, t)
        if (before === undefined ? !text : before === text) return null
        const value = (x: string) => (f.code ? <pre>{x}</pre> : x || <span className="faint">{t('outside.nothing')}</span>)
        return (
          <div key={f.key}>
            <dt>{t(f.key)}</dt>
            {before === undefined ? (
              <dd>{value(text)}</dd>
            ) : (
              <dd className="outside-def__pair">
                <div>
                  <span className="faint">{t('outside.approvedThen')}</span>
                  {value(before)}
                </div>
                <div>
                  <span className="faint">{t('outside.now')}</span>
                  {value(text)}
                </div>
              </dd>
            )}
          </div>
        )
      })}
    </dl>
  )
}

function ToolItem({ s, tool, usable, title }: { s: OutsideServer; tool: OutsideTool; usable: { canRead: string[]; canChange: string[] }; title: (id: string) => string }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [picked, setPicked] = useState<string[] | null>(null)
  const [busy, setBusy] = useState(false)
  const agents = picked ?? tool.agents
  const def = tool.now ?? tool.approved
  const changed = tool.state === 'changed'
  const choosable = !!tool.now && tool.state !== 'tooBig'
  const dirty = changed ? agents.length > 0 : [...agents].sort().join() !== [...tool.agents].sort().join()

  const choose = async (list: string[]) => {
    setBusy(true)
    try {
      await api.put(`${LIST}/${s.id}/tool`, { name: tool.name, mark: tool.mark, agents: list })
      setPicked(null)
      toast({ text: t(list.length ? 'outside.toolOn' : 'outside.toolOff', { tool: plain(tool.name) }) })
    } catch (x) {
      toast({ text: said(t, x), tone: 'error' })
    } finally {
      setBusy(false)
      invalidate(LIST)
    }
  }

  return (
    <details className="outside-tool" data-state={tool.state}>
      <summary>
        <ChevronRight className="outside-tool__chev" aria-hidden="true" />
        <span className="mono outside-tool__name">{plain(tool.name)}</span>
        {def && !def.readOnly && <span className="badge">{t('outside.changes')}</span>}
        <span className="outside-tool__state">
          {tool.state === 'on' ? tool.agents.map(title).join(', ') : t(`outside.state.${tool.state}`)}
        </span>
      </summary>
      <div className="outside-tool__body">
        {changed && (
          <div className="callout" data-tone="warn">
            <AlertTriangle /> {t('outside.changedBody')}
          </div>
        )}
        {def && <Definition now={def} was={changed ? tool.approved : undefined} />}
        <p className="faint outside-tool__alias">
          {t('outside.alias')} <span className="mono">{tool.alias}</span>
        </p>
        {choosable && def && (
          <>
            <fieldset className="outside-agents">
              <legend>{t('outside.who')}</legend>
              {(def.readOnly ? usable.canRead : usable.canChange).map((id) => (
                <label key={id}>
                  <input type="checkbox" checked={agents.includes(id)} onChange={(e) => setPicked(e.target.checked ? [...agents, id] : agents.filter((x) => x !== id))} />
                  {title(id)}
                </label>
              ))}
            </fieldset>
            {!def.readOnly && <p className="faint outside-tool__alias">{t('outside.changesHint')}</p>}
          </>
        )}
        <div className="row">
          {choosable && (
            <button type="button" className="btn btn--sm" disabled={busy || !dirty} aria-busy={busy} onClick={() => choose(agents)}>
              {t(changed ? 'outside.approveNew' : 'action.save')}
            </button>
          )}
          {tool.approved && tool.state !== 'on' && (
            <button type="button" className="btn btn--sm btn--ghost" disabled={busy} onClick={() => choose([])}>
              {t('outside.leaveOff')}
            </button>
          )}
        </div>
      </div>
    </details>
  )
}

function ServerRow({ s, editing, onEdit, onDone, usable, title }: { s: OutsideServer; editing: boolean; onEdit: () => void; onDone: () => void; usable: OutsideServers; title: (id: string) => string }) {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const test = async () => {
    setBusy(true)
    try {
      await api.post(`${LIST}/${s.id}/test`)
    } catch (x) {
      toast({ text: said(t, x), tone: 'error' })
    } finally {
      setBusy(false)
      invalidate(LIST)
    }
  }
  const remove = async () => {
    if (!(await confirm({ title: t('outside.deleteTitle', { name: s.name }), body: t('outside.deleteBody'), action: t('outside.delete'), danger: true }))) return
    try {
      await api.del(`${LIST}/${s.id}`)
      invalidate(LIST)
      onDone()
    } catch (x) {
      toast({ text: said(t, x), tone: 'error' })
    }
  }
  const on = s.tools.filter((x) => x.state === 'on').length
  const changed = s.tools.filter((x) => x.state === 'changed').length
  return (
    <div className="ai-conn">
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{s.name}</strong>
          <span className="ai-conn__line">
            <span className="mono">{s.url}</span>
            {' · '}
            {t(s.home ? 'outside.home' : 'outside.internet')}
          </span>
          <span className="ai-conn__line">{t('outside.count', { on, all: s.tools.length })}</span>
          {changed > 0 && <span className="ai-conn__warn">{t('outside.changedCount', { n: changed })}</span>}
          {s.error && <span className="ai-conn__error" title={s.error}>{t('outside.failed', { error: s.error })}</span>}
        </div>
        <div className="ai-conn__actions">
          {busy ? (
            <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              <Loader2 className="spin" size={14} style={{ verticalAlign: -2 }} /> {t('ai.testing')}
            </span>
          ) : s.checkedAt ? (
            <span className="badge" data-status={s.error ? 'down' : 'up'} title={fmt.rel(new Date(s.checkedAt).toISOString())}>
              {t(s.error ? 'ai.failShort' : 'outside.ok')}
            </span>
          ) : null}
          <button type="button" className="btn btn--sm" onClick={test} disabled={busy}>
            <PlugZap /> {t('ai.test')}
          </button>
          <button type="button" className="icon-btn" onClick={onEdit} aria-label={t('ai.editName', { name: s.name })} aria-expanded={editing}>
            <Pencil />
          </button>
        </div>
      </div>
      {editing && <ServerForm s={s} onDone={onDone} onDelete={remove} />}
      {s.tools.length > 0 && (
        <div className="outside-tools">
          {s.tools.map((x) => (
            <ToolItem key={x.name + x.mark} s={s} tool={x} usable={usable} title={title} />
          ))}
        </div>
      )}
    </div>
  )
}

/** Settings › AI: other people's MCP servers and which of their tools each agent uses. */
export function OutsideTools() {
  const { t } = useI18n()
  const q = useQuery<OutsideServers>(LIST)
  const agents = useQuery<AgentSummary[]>('/agents')
  const [editing, setEditing] = useState<number | 'new' | null>(null)
  const title = (id: string) => agents.data?.find((a) => a.id === id)?.title ?? id
  const list = q.data?.servers
  return (
    <Block
      title={t('outside.title')}
      hint={t('outside.intro')}
      control={
        list &&
        editing !== 'new' && (
          <button type="button" className="btn btn--sm" onClick={() => setEditing('new')}>
            <Plus /> {t('outside.add')}
          </button>
        )
      }
    >
      {q.error ? (
        <div className="set-block__body">
          <ErrorState error={q.error} onRetry={q.reload} />
        </div>
      ) : !list ? (
        <div className="set-block__body">
          <Skeleton h={48} />
        </div>
      ) : (
        <>
          {list.length === 0 && editing !== 'new' && <p className="set-block__body set-empty">{t('outside.empty')}</p>}
          {editing === 'new' && <ServerForm onDone={() => setEditing(null)} />}
          {list.map((s) => (
            <ServerRow key={s.id} s={s} usable={q.data!} title={title} editing={editing === s.id} onEdit={() => setEditing(editing === s.id ? null : s.id)} onDone={() => setEditing(null)} />
          ))}
        </>
      )}
    </Block>
  )
}
