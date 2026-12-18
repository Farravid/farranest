import { Check, Copy, ExternalLink, Search, ShieldAlert, X } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Approval, McpTool, OpenApiDoc } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Segmented, Skeleton } from '../components/ui'
import { useI18n, type Key } from '../i18n'

const mcpUrl = () => new URL('api/v1/mcp', window.location.href.split('#')[0]).toString()
const specUrl = () => new URL('api/v1/openapi.json', window.location.href.split('#')[0]).toString()

type Client = 'generic' | 'claude' | 'n8n'

/** MCP client configuration for a token (or a placeholder when none is at hand). */
export function mcpSnippet(client: Client, token = 'farranest_…') {
  const url = mcpUrl()
  if (client === 'claude') return `claude mcp add --transport http farranest ${url} \\\n  --header "Authorization: Bearer ${token}"`
  if (client === 'n8n')
    return `Nodo «MCP Client Tool»
  Endpoint:        ${url}
  Server Transport: HTTP Streamable
  Authentication:  Header Auth
    Name:  Authorization
    Value: Bearer ${token}`
  return JSON.stringify({ mcpServers: { farranest: { type: 'http', url, headers: { Authorization: `Bearer ${token}` } } } }, null, 2)
}

export function McpSnippets({ token }: { token?: string }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [client, setClient] = useState<Client>('generic')
  const text = mcpSnippet(client, token)
  return (
    <div className="stack" style={{ gap: 'var(--s-2)' }}>
      <Segmented<Client>
        label={t('mcp.client')}
        value={client}
        onChange={setClient}
        options={[
          { value: 'generic', label: t('mcp.generic') },
          { value: 'claude', label: 'Claude Code' },
          { value: 'n8n', label: 'n8n' },
        ]}
      />
      <pre className="code-block">{text}</pre>
      <button
        className="btn btn--sm"
        style={{ alignSelf: 'flex-start' }}
        onClick={async () => {
          await navigator.clipboard?.writeText(text)
          toast({ text: t('action.copied') })
        }}
      >
        <Copy /> {t('action.copy')}
      </button>
    </div>
  )
}

function Countdown({ until }: { until: string }) {
  const { t, fmt } = useI18n()
  const [, tick] = useState(0)
  useEffect(() => {
    const id = window.setInterval(() => tick((n) => n + 1), 30_000)
    return () => window.clearInterval(id)
  }, [])
  const left = new Date(until).getTime() - Date.now()
  return <span className="faint">{left > 0 ? t('approvals.expiresIn', { d: fmt.dur(left) }) : t('approvals.expired')}</span>
}

const APPROVAL_STATUS = { pending: 'pending', approved: 'up', rejected: 'paused', expired: 'unknown', failed: 'down' } as const

export function Approvals() {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const q = useQuery<Approval[]>('/approvals')
  const decide = async (a: Approval, verb: 'approve' | 'reject') => {
    if (verb === 'approve') {
      const ok = await confirm({
        title: t('approvals.approveTitle'),
        body: t('approvals.approveBody', { action: a.summary, who: a.requestedBy.replace(/^key:/, '') }),
        action: t('approvals.approveAction'),
        danger: true,
      })
      if (!ok) return
    }
    try {
      await api.post(`/approvals/${a.id}/${verb}`)
      invalidate('/approvals')
      invalidate('/review')
      toast({ text: verb === 'approve' ? t('approvals.approved') : t('approvals.rejected') })
    } catch (e) {
      toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const pending = (q.data ?? []).filter((a) => a.status === 'pending')
  const decided = (q.data ?? []).filter((a) => a.status !== 'pending')
  return (
    <section className="section">
      <h2>{t('settings.approvals')}</h2>
      <p>{t('approvals.intro')}</p>
      {q.error ? (
        <ErrorState error={q.error} onRetry={q.reload} />
      ) : !q.data ? (
        <div className="panel">
          <div className="panel__body stack">
            <Skeleton />
            <Skeleton />
          </div>
        </div>
      ) : (
        <>
          <div className="panel" style={{ marginBottom: 'var(--s-4)' }}>
            {pending.length === 0 ? (
              <EmptyState icon={<ShieldAlert />} title={t('approvals.emptyTitle')} body={t('approvals.emptyBody')} />
            ) : (
              pending.map((a) => (
                <div className="review__item" key={a.id}>
                  <ShieldAlert size={18} style={{ color: 'var(--down)', flex: 'none' }} aria-hidden="true" />
                  <div style={{ flex: 1, minWidth: 0 }}>
                    <div style={{ fontWeight: 500 }}>{a.summary}</div>
                    <div className="tray__meta">
                      <span className="mono">{a.action}</span> · {a.requestedBy.startsWith('key:') && <span className="badge badge--accent">{a.requestedBy.replace(/^key:/, '')}</span>}{' '}
                      {fmt.rel(a.requestedAt)} · <Countdown until={a.expiresAt} />
                    </div>
                    {a.detail && (
                      <details className="adetail" open>
                        <summary>{t('approvals.detail')}</summary>
                        <pre className="code-block diff">
                          {a.detail.split('\n').map((l, i) => (
                            <span key={i} data-op={l[0] === '+' ? 'add' : l[0] === '-' ? 'del' : undefined}>
                              {l}
                              {'\n'}
                            </span>
                          ))}
                        </pre>
                      </details>
                    )}
                  </div>
                  <div className="row">
                    <button className="btn btn--sm btn--ghost" onClick={() => decide(a, 'reject')}>
                      <X /> {t('machines.reject')}
                    </button>
                    <button className="btn btn--sm btn--danger" onClick={() => decide(a, 'approve')}>
                      <Check /> {t('machines.approve')}
                    </button>
                  </div>
                </div>
              ))
            )}
          </div>
          {decided.length > 0 && (
            <div className="panel">
              <ul className="events">
                {decided.map((a) => (
                  <li key={a.id} style={{ gridTemplateColumns: 'auto minmax(0,1fr) auto' }}>
                    <span className="badge" data-status={APPROVAL_STATUS[a.status]}>
                      {t(`approval.${a.status}` as Key)}
                    </span>
                    <div style={{ minWidth: 0 }}>
                      <div>{a.summary}</div>
                      <div className="faint">
                        {a.requestedBy.replace(/^key:/, '')} → {a.decidedBy ?? '—'}
                        {a.result && ` · ${a.result}`}
                      </div>
                    </div>
                    <span className="faint num">{fmt.dateTime(a.decidedAt ?? a.requestedAt)}</span>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </>
      )}
    </section>
  )
}

const METHODS = ['get', 'post', 'put', 'patch', 'delete'] as const

export function ApiAndMcp() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const spec = useQuery<OpenApiDoc>('/openapi.json')
  const tools = useQuery<McpTool[]>('/mcp/tools')
  const [q, setQ] = useState('')

  const groups = useMemo(() => {
    const out = new Map<string, { method: string; path: string; summary: string; scopes: string[] }[]>()
    const n = q.trim().toLowerCase()
    for (const [path, ops] of Object.entries(spec.data?.paths ?? {})) {
      for (const m of METHODS) {
        const op = ops[m]
        if (!op) continue
        const row = { method: m, path, summary: op.summary ?? '', scopes: op['x-farranest-scopes'] ?? [] }
        if (n && !`${m} ${path} ${row.summary} ${row.scopes.join(' ')}`.toLowerCase().includes(n)) continue
        const tag = op.tags?.[0] ?? 'otros'
        out.set(tag, [...(out.get(tag) ?? []), row])
      }
    }
    return [...out.entries()]
  }, [spec.data, q])
  const count = groups.reduce((a, [, l]) => a + l.length, 0)

  const copy = async (text: string) => {
    await navigator.clipboard?.writeText(text)
    toast({ text: t('action.copied') })
  }

  return (
    <>
      <section className="section">
        <h2>{t('mcp.title')}</h2>
        <p>{t('mcp.intro')}</p>
        <div className="panel">
          <div className="setting-row" style={{ flexWrap: 'wrap' }}>
            <div className="setting-row__text">
              <strong>{t('mcp.url')}</strong>
              <span className="mono">{mcpUrl()}</span>
            </div>
            <button className="btn btn--sm" onClick={() => copy(mcpUrl())}>
              <Copy /> {t('action.copy')}
            </button>
          </div>
          <div className="panel__body" style={{ borderTop: '1px solid var(--line)' }}>
            <McpSnippets />
            <p className="faint" style={{ fontSize: 'var(--text-sm)', marginTop: 'var(--s-3)' }}>
              {t('mcp.keyHint')}
            </p>
          </div>
        </div>
      </section>
      <section className="section">
        <h2>{t('mcp.toolsTitle')}</h2>
        <p>{t('mcp.toolsIntro')}</p>
        <div className="panel table-wrap">
          {tools.error ? (
            <ErrorState error={tools.error} onRetry={tools.reload} />
          ) : !tools.data ? (
            <div className="panel__body stack">
              <Skeleton />
              <Skeleton />
            </div>
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>{t('mcp.tool')}</th>
                  <th>{t('mcp.does')}</th>
                  <th>{t('apikeys.scopes')}</th>
                </tr>
              </thead>
              <tbody>
                {tools.data.map((tl) => (
                  <tr key={tl.name}>
                    <td>
                      <span className="mono">{tl.name}</span>
                      {tl.destructive ? (
                        <div>
                          <span className="badge" data-status="down">
                            {t('mcp.needsApproval')}
                          </span>
                        </div>
                      ) : tl.readOnly ? (
                        <div className="faint">{t('mcp.readOnly')}</div>
                      ) : null}
                    </td>
                    <td>{tl.description}</td>
                    <td>
                      <span className="row" style={{ flexWrap: 'wrap', gap: 4 }}>
                        {tl.scopes.map((s) => (
                          <span key={s} className="badge">
                            {t(`scope.${s}` as Key)}
                          </span>
                        ))}
                      </span>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </section>
      <section className="section">
        <h2>{t('api.title')}</h2>
        <p>
          {t('api.intro')}{' '}
          <a href={specUrl()} target="_blank" rel="noopener">
            openapi.json <ExternalLink size={12} />
          </a>
        </p>
        <div className="toolbar">
          <div className="search-input" style={{ marginLeft: 0 }}>
            <Search />
            <input className="input" type="search" placeholder={t('api.filter')} aria-label={t('api.filter')} value={q} onChange={(e) => setQ(e.target.value)} />
          </div>
          {spec.data && <span className="faint">{t('api.count', { n: count })}</span>}
        </div>
        {spec.error ? (
          <ErrorState error={spec.error} onRetry={spec.reload} />
        ) : !spec.data ? (
          <Skeleton h={200} r={14} />
        ) : count === 0 ? (
          <div className="panel">
            <EmptyState icon={<Search />} title={t('uptime.noMatchTitle')} body={t('uptime.noMatchBody')} />
          </div>
        ) : (
          groups.map(([tag, ops]) => (
            <div className="panel" key={tag} style={{ marginBottom: 'var(--s-3)' }}>
              <div className="panel__header">
                <h3 className="panel__title">{spec.data?.tags?.find((x) => x.name === tag)?.description ?? tag}</h3>
                <span className="faint num">{ops.length}</span>
              </div>
              {ops.map((o) => (
                <div className="op-row" key={o.method + o.path}>
                  <span className="op-method" data-method={o.method}>
                    {o.method.toUpperCase()}
                  </span>
                  <span className="mono truncate" title={o.path}>
                    {o.path.replace(/^\/api\/v1/, '')}
                  </span>
                  <span className="muted">{o.summary}</span>
                  <span className="row" style={{ gap: 4, flexWrap: 'wrap' }}>
                    {o.scopes.length === 0 ? (
                      <span className="faint">{t('api.public')}</span>
                    ) : (
                      o.scopes.map((s) => (
                        <span key={s} className="badge">
                          {t(`scope.${s}` as Key)}
                        </span>
                      ))
                    )}
                  </span>
                </div>
              ))}
            </div>
          ))
        )}
      </section>
    </>
  )
}
