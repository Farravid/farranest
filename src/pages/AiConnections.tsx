import { AlertTriangle, Bot, Loader2, Pencil, Plus, PlugZap } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { AiConnection, AiProvider, AiTestResult, Settings } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Skeleton, Switch } from '../components/ui'
import { useI18n, type T } from '../i18n'

/** Claude Code's models, by the CLI's aliases. */
export const claudeModels = ['sonnet', 'opus', 'haiku']

const defaultName: Record<AiProvider, string> = { openai: 'Local', anthropic: 'Anthropic', 'claude-code': 'Claude' }

/** The provider's usual name, with « 2», « 3»… when another connection has it (names are unique). */
function freeName(p: AiProvider, taken: string[]) {
  const used = new Set(taken.map((n) => n.toLowerCase()))
  let name = defaultName[p]
  for (let i = 2; used.has(name.toLowerCase()); i++) name = `${defaultName[p]} ${i}`
  return name
}

export function providerLabel(t: T, p: string) {
  if (p === 'claude-code') return t('ai.claudeCode')
  if (p === 'anthropic') return t('ai.anthropic')
  return t('ai.openai')
}

/** «Claude Code (subscription) · sonnet» or «OpenAI-compatible · qwen · llm.home.arpa». */
function connLine(t: T, c: AiConnection) {
  const host = c.baseUrl.replace(/^https?:\/\//, '').replace(/\/.*$/, '')
  return [providerLabel(t, c.provider), c.model, c.provider === 'openai' ? host : ''].filter(Boolean).join(' · ')
}

interface Draft {
  name: string
  provider: AiProvider
  baseUrl: string
  model: string
  key: string
  makeDefault: boolean
}

/**
 * The form of one connection: only the fields of its provider. Without c it
 * creates one. onSaved gets the saved connection.
 */
export function ConnectionForm({
  c,
  taken = [],
  onSaved,
  onCancel,
  onDelete,
  submitLabel,
  cancelLabel,
}: {
  c?: AiConnection
  /** The names already in use, for a new connection's suggested name. */
  taken?: string[]
  onSaved: (c: AiConnection) => void
  onCancel?: () => void
  onDelete?: () => void
  submitLabel?: string
  cancelLabel?: string
}) {
  const { t } = useI18n()
  const [d, setD] = useState<Draft>(
    c ? { name: c.name, provider: c.provider, baseUrl: c.baseUrl, model: c.model, key: '', makeDefault: false } : { name: freeName('openai', taken), provider: 'openai', baseUrl: '', model: '', key: '', makeDefault: false },
  )
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const set = (p: Partial<Draft>) => setD({ ...d, ...p })
  const cc = d.provider === 'claude-code'
  const kept = !!c?.hasKey && c.provider === d.provider && (cc || c.baseUrl === d.baseUrl.trim().replace(/\/+$/, ''))

  const changeProvider = (provider: AiProvider) => {
    const name = !c && d.name === freeName(d.provider, taken) ? freeName(provider, taken) : d.name
    const model = provider === 'claude-code' ? (claudeModels.includes(d.model) ? d.model : 'sonnet') : d.provider === 'claude-code' ? '' : d.model
    set({ provider, name, model, baseUrl: provider === 'claude-code' ? '' : d.baseUrl })
  }

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    setBusy(true)
    const body: Record<string, unknown> = { name: d.name.trim(), provider: d.provider, baseUrl: cc ? '' : d.baseUrl.trim(), model: d.model.trim() }
    if (d.key) body.key = d.key
    if (d.makeDefault) body.default = true
    try {
      onSaved(c ? await api.put<AiConnection>(`/settings/ai/connections/${c.id}`, body) : await api.post<AiConnection>('/settings/ai/connections', body))
    } catch (x) {
      setErr(x instanceof ApiError && x.message !== x.code ? x.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={save} className="stack" style={{ gap: 'var(--s-4)' }}>
      <div className="form-grid">
        <Field label={t('ai.name')}>{(id) => <input id={id} className="input" value={d.name} onChange={(e) => set({ name: e.target.value })} required maxLength={60} />}</Field>
        <Field label={t('ai.provider')}>
          {(id) => (
            <select id={id} className="select" value={d.provider} onChange={(e) => changeProvider(e.target.value as AiProvider)}>
              <option value="openai">{t('ai.openai')}</option>
              <option value="anthropic">{t('ai.anthropic')}</option>
              <option value="claude-code">{t('ai.claudeCode')}</option>
            </select>
          )}
        </Field>
        {cc && (
          <p className="faint span-2" style={{ margin: 0, fontSize: 'var(--text-sm)' }}>
            {t('ai.ccHint')}
          </p>
        )}
        {!cc && (
          <Field label={t('ai.baseUrl')} className="span-2" hint={d.provider === 'anthropic' ? t('ai.baseUrlAnthropic') : t('ai.baseUrlHint')}>
            {(id, h) => (
              <input
                id={id}
                aria-describedby={h}
                className="input mono"
                value={d.baseUrl}
                placeholder={d.provider === 'anthropic' ? 'https://api.anthropic.com' : 'http://192.168.1.10:8080/v1'}
                onChange={(e) => set({ baseUrl: e.target.value })}
                required={d.provider === 'openai'}
              />
            )}
          </Field>
        )}
        <Field label={t('ai.model')}>
          {(id) =>
            cc ? (
              <select id={id} className="select" value={d.model} onChange={(e) => set({ model: e.target.value })}>
                {(claudeModels.includes(d.model) ? claudeModels : [...claudeModels, d.model]).map((m) => (
                  <option key={m} value={m}>
                    {m}
                  </option>
                ))}
              </select>
            ) : (
              <input id={id} className="input mono" value={d.model} onChange={(e) => set({ model: e.target.value })} placeholder={d.provider === 'anthropic' ? 'claude-sonnet-5-5' : 'qwen3:8b'} required />
            )
          }
        </Field>
        <Field
          label={cc ? t('ai.ccToken') : t('ai.key')}
          className="span-2"
          hint={kept ? (cc ? t('ai.ccTokenKeep') : t('ai.keyKeep')) : cc ? t('ai.ccTokenHint') : d.provider === 'anthropic' ? t('ai.keyHintAnthropic') : t('ai.keyHint')}
        >
          {(id, h) => <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" value={d.key} onChange={(e) => set({ key: e.target.value })} required={d.provider !== 'openai' && !kept} />}
        </Field>
        {c && !c.default && (
          <label className="row span-2" style={{ gap: 'var(--s-2)', fontSize: 'var(--text-sm)' }}>
            <input type="checkbox" checked={d.makeDefault} onChange={(e) => set({ makeDefault: e.target.checked })} />
            {t('ai.makeDefault')}
          </label>
        )}
      </div>
      {err && (
        <div className="callout" data-tone="error" role="alert">
          <AlertTriangle /> {err}
        </div>
      )}
      <div className="row" style={{ flexWrap: 'wrap' }}>
        {onDelete && (
          <button type="button" className="btn btn--ghost" onClick={onDelete}>
            {t('ai.delete')}
          </button>
        )}
        <span className="spacer" />
        {onCancel && (
          <button type="button" className="btn btn--ghost" onClick={onCancel}>
            {cancelLabel ?? t('action.cancel')}
          </button>
        )}
        <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
          {submitLabel ?? t('action.save')}
        </button>
      </div>
    </form>
  )
}

/** The last «Probar», in a few words. */
function TestState({ test, busy }: { test: AiTestResult | null; busy: boolean }) {
  const { t, fmt } = useI18n()
  if (busy)
    return (
      <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
        <Loader2 className="spin" size={14} style={{ verticalAlign: -2 }} /> {t('ai.testing')}
      </span>
    )
  if (!test)
    return (
      <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
        {t('ai.never')}
      </span>
    )
  return (
    <span className="badge" data-status={test.ok ? 'up' : 'down'} title={test.at ? fmt.rel(test.at) : undefined}>
      {test.ok ? t('ai.okShort', { ms: fmt.int(test.latencyMs) }) : t('ai.failShort')}
    </span>
  )
}

function ConnectionRow({ c, editing, onEdit, onDone }: { c: AiConnection; editing: boolean; onEdit: () => void; onDone: () => void }) {
  const { t } = useI18n()
  const { confirm, toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const test = async () => {
    setBusy(true)
    try {
      await api.post<AiTestResult>(`/settings/ai/connections/${c.id}/test`)
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
      invalidate('/settings')
    }
  }
  const remove = async () => {
    if (!(await confirm({ title: t('ai.deleteTitle', { name: c.name }), body: t('ai.deleteBody'), action: t('ai.delete'), danger: true }))) return
    try {
      await api.del(`/settings/ai/connections/${c.id}`)
      invalidate('/settings')
      onDone()
      toast({ text: t('ai.deleted') })
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }
  return (
    <div className="ai-conn">
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>
            {c.name}
            {c.default && (
              <span className="badge badge--accent" style={{ marginLeft: 'var(--s-2)' }}>
                {t('ai.default')}
              </span>
            )}
          </strong>
          <span className="mono">{connLine(t, c)}</span>
          {c.provider === 'claude-code' && !c.hasKey && (
            <span style={{ display: 'block', color: 'var(--warn)' }}>{t('ai.ccNoToken')}</span>
          )}
          {c.noBinary && <span style={{ display: 'block', color: 'var(--warn)' }}>{t('ai.ccNoBinary')}</span>}
          {c.test && !c.test.ok && c.test.error && (
            <span className="ai-conn__error" title={c.test.error}>
              {c.test.error}
            </span>
          )}
          {c.test?.ok && !c.test.tools && <span style={{ display: 'block', color: 'var(--warn)' }}>{t('ai.testNoTools')}</span>}
        </div>
        <div className="ai-conn__actions">
          <TestState test={c.test} busy={busy} />
          <button type="button" className="btn btn--sm" onClick={test} disabled={busy}>
            <PlugZap /> {t('ai.test')}
          </button>
          <button type="button" className="icon-btn" onClick={onEdit} aria-label={t('ai.editName', { name: c.name })} aria-expanded={editing}>
            <Pencil />
          </button>
        </div>
      </div>
      {editing && (
        <div className="panel__body ai-conn__form">
          <ConnectionForm
            key={c.id}
            c={c}
            onCancel={onDone}
            onDelete={remove}
            onSaved={() => {
              invalidate('/settings')
              onDone()
              toast({ text: t('ai.saved') })
            }}
          />
        </div>
      )}
    </div>
  )
}

/** Ajustes › IA: the switch and a short list of connections. */
export function AiSection() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<Settings>('/settings')
  const [editing, setEditing] = useState<string | null>(null)
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  const ai = q.data?.ai
  const toggle = async (enabled: boolean) => {
    try {
      await api.put('/settings/ai', { enabled })
      invalidate('/settings')
    } catch (x) {
      toast({ text: x instanceof ApiError ? x.message : t('error.generic.title'), tone: 'error' })
    }
  }
  return (
    <section className="section">
      <h2>{t('settings.ai')}</h2>
      <p>{t('ai.intro')}</p>
      <div className="panel" style={{ marginBottom: 'var(--s-4)' }}>
        <div className="setting-row">
          <div className="setting-row__text">
            <strong>{t('ai.enable')}</strong>
            <span>{t('ai.phase')}</span>
          </div>
          <Switch checked={!!ai?.enabled} onChange={toggle} label={t('ai.enable')} disabled={!ai} />
        </div>
        {ai?.source === 'auto' && (
          <div className="panel__body" style={{ borderTop: '1px solid var(--line)' }}>
            <div className="callout">
              <Bot />
              <span>{t('ai.auto', { from: ai.autoFrom || ai.connections.find((c) => c.default)?.baseUrl || '' })}</span>
            </div>
          </div>
        )}
      </div>

      <div className="panel">
        <div className="panel__header">
          <h3 className="panel__title">{t('ai.conns')}</h3>
          {ai && editing !== 'new' && (
            <button type="button" className="btn btn--sm" onClick={() => setEditing('new')} style={{ marginLeft: 'auto' }}>
              <Plus /> {t('ai.add')}
            </button>
          )}
        </div>
        {!ai ? (
          <div className="panel__body">
            <Skeleton h={48} />
          </div>
        ) : (
          <>
            {ai.connections.length === 0 && editing !== 'new' && (
              <div className="panel__body faint" style={{ fontSize: 'var(--text-sm)' }}>
                {t('ai.empty')}
              </div>
            )}
            {ai.connections.map((c) => (
              <ConnectionRow key={c.id} c={c} editing={editing === c.id} onEdit={() => setEditing(editing === c.id ? null : c.id)} onDone={() => setEditing(null)} />
            ))}
            {editing === 'new' && (
              <div className="panel__body ai-conn__form">
                <ConnectionForm
                  taken={ai.connections.map((c) => c.name)}
                  onCancel={() => setEditing(null)}
                  submitLabel={t('ai.add')}
                  onSaved={() => {
                    invalidate('/settings')
                    setEditing(null)
                    toast({ text: t('ai.saved') })
                  }}
                />
              </div>
            )}
          </>
        )}
      </div>
    </section>
  )
}
