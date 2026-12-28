import { AlertTriangle, BookOpen, ExternalLink, Map as MapIcon, RefreshCw } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { api, ApiError, isPreview } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { MapDiagram, MapFailure, MapState } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Skeleton } from '../components/ui'
import { useI18n } from '../i18n'
import { diagramLabel, orderDiagrams, pageUrl, tokenRefreshDelay } from '../lib/map'
import { Link } from '../lib/router'
import { useSession } from '../session'

const DOCS = 'https://farravid.github.io/farranest/homelab-map/'
const COMPOSE = 'docker compose --profile map up -d'

type Scope = 'changed' | 'one' | 'all'

const errText = (err: unknown, fallback: string) => (err instanceof ApiError && err.message && err.message !== err.code ? err.message : fallback)

/** The token the diagram pages are loaded with, renewed five minutes before it expires. Null in preview mode. */
function useMapToken() {
  const [token, setToken] = useState<string | null>(null)
  const [error, setError] = useState<ApiError | undefined>()
  const [attempt, setAttempt] = useState(0)
  useEffect(() => {
    if (isPreview()) return
    let timer: number | undefined
    let live = true
    let loaded = false
    const fetchToken = async () => {
      try {
        const r = await api.post<{ token: string; expiresAt: string }>('/map/token')
        if (!live) return
        loaded = true
        setToken(r.token)
        setError(undefined)
        timer = window.setTimeout(fetchToken, tokenRefreshDelay(r.expiresAt, Date.now()))
      } catch (err) {
        if (!live) return
        // The one it has is still good for a few minutes, and the open diagram doesn't need it.
        if (loaded) timer = window.setTimeout(fetchToken, 30_000)
        else setError(err instanceof ApiError ? err : new ApiError(0, { error: 'network' }))
      }
    }
    void fetchToken()
    return () => {
      live = false
      window.clearTimeout(timer)
    }
  }, [attempt])
  return { token, error, retry: () => setAttempt((a) => a + 1) }
}

export function MapPage({ query }: { query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const [poll, setPoll] = useState<number | undefined>()
  const q = useQuery<MapState>('/map', poll)
  const running = q.data?.running
  const pending = q.data?.pending
  // Poll while a run is going (and, slower, while changes wait for the debounce): no live event announces the map.
  useEffect(() => setPoll(running ? 5000 : pending ? 30000 : undefined), [running, pending])
  const tok = useMapToken()
  const [sel, setSel] = useState(query.get('d') ?? '')
  const [story, setStory] = useState(false)
  const [dialog, setDialog] = useState(false)

  const s = q.data
  const diagrams = useMemo(() => orderDiagrams(s?.diagrams ?? []), [s?.diagrams])
  const current = diagrams.find((d) => d.name === sel) ?? diagrams[0]
  const label = (d: MapDiagram) => diagramLabel(d, t('map.overview'))
  const showStory = story && !!current?.story

  const failure = (f: MapFailure) => {
    const d = diagrams.find((x) => x.name === f.name)
    const vars = { name: d ? label(d) : diagramLabel({ name: f.name, title: f.title ?? '' }, t('map.overview')), reason: t(`map.failure.${f.reason}`) }
    if (!d) return t('map.failure.new', vars)
    return f.kept ? t('map.failure.kept', { ...vars, when: fmt.dateTime(d.generatedAt) }) : t('map.failure.rules', vars)
  }

  const header = (
    <PageHeader
      title={t('sub.infra.map')}
      sub={t('map.sub')}
      actions={
        isAdmin &&
        s?.renderer.available && (
          <button className="btn" onClick={() => setDialog(true)} disabled={s.running} aria-busy={s.running}>
            <RefreshCw /> {t('map.regenerate')}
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
        <Skeleton w={360} h={32} />
        <div style={{ height: 16 }} />
        <Skeleton h={640} r={16} />
      </div>
    )

  let body
  if (!current) {
    if (!s.renderer.available)
      body = (
        <EmptyState
          icon={<MapIcon />}
          title={t('map.noRenderer.title')}
          body={t('map.noRenderer.body')}
          action={
            <>
              <pre className="code-block">{COMPOSE}</pre>
              <a className="btn" href={DOCS} target="_blank" rel="noopener">
                <ExternalLink /> {t('map.docs')}
              </a>
            </>
          }
        />
      )
    else if (s.last?.error && !s.running)
      body = <EmptyState icon={<AlertTriangle />} title={t('map.failed.title')} body={t('map.failed.body', { error: s.last.error })} />
    else if (s.running || s.pending) body = <EmptyState icon={<MapIcon />} title={t('map.drawing.title')} body={t('map.drawing.body')} />
    else
      body = (
        <EmptyState
          icon={<MapIcon />}
          title={t('map.empty.title')}
          body={t('map.empty.body')}
          action={
            <Link className="btn" to="/infrastructure/machines">
              {t('map.empty.action')}
            </Link>
          }
        />
      )
  } else {
    const by = current.by === 'ai' ? (current.model ? t('map.byAi', { model: current.model }) : t('map.byAiNoModel')) : t('map.byRules')
    body = (
      <>
        {!s.renderer.available && (
          <div className="callout map-notice" data-tone="warn" role="status">
            <AlertTriangle />
            <span>
              {t('map.rendererDown')}{' '}
              <a href={DOCS} target="_blank" rel="noopener">
                {t('map.docs')}
              </a>
            </span>
          </div>
        )}
        {s.last?.error && !s.running && (
          <div className="callout map-notice" data-tone="error" role="alert">
            <AlertTriangle />
            <span>
              <strong>{t('map.lastError')}</strong> · {s.last.error}
            </span>
          </div>
        )}
        {!!s.failed?.length && (
          <div className="callout map-notice" data-tone="warn" role="status">
            <AlertTriangle />
            <div>
              {s.failed.map((f) => (
                <p key={f.name}>{failure(f)}</p>
              ))}
              {!!s.missing?.length && <p>{t('map.failure.missing', { names: s.missing.join(', ') })}</p>}
            </div>
          </div>
        )}
        <div className="map-bar">
          <div className="tabs map-tabs" role="tablist" aria-label={t('map.diagrams')}>
            {diagrams.map((d) => (
              <button key={d.name} role="tab" aria-selected={d === current} aria-controls="map-frame" onClick={() => setSel(d.name)}>
                {label(d)}
              </button>
            ))}
          </div>
          {current.story && (
            <div className="filter-tabs">
              <button aria-pressed={showStory} onClick={() => setStory(!story)}>
                <BookOpen size={14} /> {t('map.story')}
              </button>
            </div>
          )}
        </div>
        <p className="map-status figures">
          <span>{by}</span>
          <span>{t('map.generated', { when: fmt.rel(current.generatedAt) })}</span>
          {s.last && s.last.by === 'ai' && s.last.tokens > 0 && <span className="num">{t('map.tokens', { n: fmt.int(s.last.tokens) })}</span>}
          {s.pending && !s.running && <span>{s.next ? t('map.pendingAt', { when: fmt.dateTime(s.next) }) : t('map.pending')}</span>}
          {s.running && <span>{t('map.running')}</span>}
        </p>
        <div className="map-frame" id="map-frame" role="tabpanel">
          {isPreview() ? (
            <p className="map-frame__placeholder">{t('map.preview')}</p>
          ) : tok.error ? (
            <ErrorState error={tok.error} onRetry={tok.retry} />
          ) : !tok.token ? (
            <Skeleton h={640} r={0} />
          ) : (
            <iframe
              src={pageUrl(tok.token, current.name, showStory, current.generatedAt)}
              title={t('map.frameTitle', { name: label(current) })}
              sandbox="allow-scripts allow-downloads"
              referrerPolicy="no-referrer"
            />
          )}
        </div>
      </>
    )
  }

  return (
    <div className="page">
      {header}
      {body}
      {dialog && <RegenerateDialog state={s} current={current} label={current ? label(current) : ''} onClose={() => setDialog(false)} />}
    </div>
  )
}

function RegenerateDialog({ state, current, label, onClose }: { state: MapState; current?: MapDiagram; label: string; onClose: () => void }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const ref = useRef<HTMLDialogElement>(null)
  const [scope, setScope] = useState<Scope>('changed')
  const [text, setText] = useState(state.last?.instructions ?? '')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    ref.current?.showModal()
  }, [])

  const scopes: [Scope, string][] = [
    ['changed', t('map.scope.changed')],
    ...(current ? [['one', t('map.scope.one', { name: label })] as [Scope, string]] : []),
    ['all', t('map.scope.all')],
  ]

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const r = await api.post<{ started: boolean; message?: string }>('/map/regenerate', {
        scope,
        diagram: scope === 'one' ? current?.name : undefined,
        instructions: state.ai && text.trim() ? text.trim() : undefined,
      })
      toast({ text: r.started ? t('map.started') : (r.message ?? t('map.started')) })
      invalidate('/map', true)
      ref.current?.close()
    } catch (err) {
      setError(errText(err, t('error.generic.title')))
    } finally {
      setBusy(false)
    }
  }

  return (
    <dialog ref={ref} className="dialog" onClose={onClose} aria-labelledby="map-regen-title">
      <form onSubmit={submit}>
        <div className="dialog__body stack">
          <h2 id="map-regen-title">{t('map.dlg.title')}</h2>
          <div className="field">
            <span className="field__label" id="map-scope-label">
              {t('map.dlg.scope')}
            </span>
            <div className="map-scopes" role="radiogroup" aria-labelledby="map-scope-label">
              {scopes.map(([v, l]) => (
                <label key={v} className="mode-option" data-checked={scope === v || undefined}>
                  <input type="radio" name="map-scope" checked={scope === v} onChange={() => setScope(v)} />
                  <span>{l}</span>
                </label>
              ))}
            </div>
          </div>
          {state.ai ? (
            <Field label={t('map.dlg.instructions')} hint={t('map.dlg.count', { n: [...text].length, max: state.maxInstructions })}>
              {(id, h) => <textarea id={id} aria-describedby={h} className="textarea" rows={4} maxLength={state.maxInstructions} value={text} onChange={(e) => setText(e.target.value)} />}
            </Field>
          ) : (
            <p className="field__hint">
              {t('map.dlg.noAi')}{' '}
              <Link to="/automation/pilot">{t('map.dlg.openPilot')}</Link>
            </p>
          )}
          {error && (
            <div className="callout" data-tone="error" role="alert">
              <AlertTriangle />
              <span>{error}</span>
            </div>
          )}
        </div>
        <div className="dialog__foot">
          <button type="button" className="btn btn--ghost" onClick={() => ref.current?.close()}>
            {t('action.cancel')}
          </button>
          <button type="submit" className="btn btn--primary" disabled={busy} aria-busy={busy}>
            <RefreshCw /> {t('map.dlg.start')}
          </button>
        </div>
      </form>
    </dialog>
  )
}
