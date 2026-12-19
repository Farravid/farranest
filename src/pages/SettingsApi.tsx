import { Copy, ExternalLink } from 'lucide-react'
import { useState } from 'react'
import { api, ApiError } from '../api/client'
import { setQueryData, useQuery } from '../api/store'
import type { Settings } from '../api/types'
import { useFeedback } from '../components/feedback'
import { Segmented, Skeleton, Switch } from '../components/ui'
import { useI18n } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { Block, Row, SectionHead } from './settingsKit'

// The Farranest address from Alerts, when set: an agent on another machine cannot use 127.0.0.1.
function useBase() {
  const pub = useQuery<Settings>('/settings').data?.general.publicUrl
  return pub ? pub.replace(/\/*$/, '/') : window.location.href.split('#')[0]
}
const mcpUrl = (base: string) => new URL('api/v1/mcp', base).toString()
const specUrl = (base: string) => new URL('api/v1/openapi.json', base).toString()
const metricsUrl = (base: string) => new URL('api/v1/metrics', base).toString()

/** A Prometheus scrape job for this Farranest; the key goes in a file next to prometheus.yml. */
export function scrapeConfig(base: string) {
  const u = new URL(metricsUrl(base))
  return `scrape_configs:
  - job_name: farranest
    scheme: ${u.protocol.replace(':', '')}
    metrics_path: ${u.pathname}
    authorization:
      credentials_file: /etc/prometheus/farranest.key
    static_configs:
      - targets: ['${u.host}']`
}

type Client = 'generic' | 'claude' | 'n8n'

/** MCP client configuration for a token (or a placeholder when none is at hand). */
export function mcpSnippet(client: Client, base: string, token = 'farranest_…') {
  const url = mcpUrl(base)
  if (client === 'claude') return `claude mcp add --transport http farranest ${url} \\\n  --header "Authorization: Bearer ${token}"`
  if (client === 'n8n')
    return `MCP Client Tool node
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
  const text = mcpSnippet(client, useBase(), token)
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

const DOCS = 'https://farravid.github.io/farranest/mcp/'
const PROM_DOCS = 'https://farravid.github.io/farranest/prometheus/'

/** The Prometheus endpoint: off until an admin turns it on; scraped with a key that has «read». */
function PrometheusBlock({ base }: { base: string }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const { isAdmin } = useSession()
  const q = useQuery<Settings>('/settings')
  const [busy, setBusy] = useState(false)
  const on = q.data?.metrics?.enabled ?? false
  const toggle = async (enabled: boolean) => {
    setBusy(true)
    try {
      setQueryData('/settings', await api.put<Settings>('/settings/metrics', { enabled }))
      toast({ text: t('settings.saved'), undo: { action: 'settings.metrics', target: 'metrics' } })
    } catch (err) {
      toast({ text: err instanceof ApiError && err.message ? err.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const snippet = scrapeConfig(base)
  return (
    <Block
      title={t('set.prometheus')}
      hint={t('set.prometheusHint')}
      control={q.data ? <Switch checked={on} disabled={!isAdmin || busy} onChange={toggle} label={t('set.prometheus')} /> : <Skeleton w={40} h={22} />}
    >
      {on && (
        <div className="set-block__body stack" style={{ gap: 'var(--s-2)' }}>
          <p className="set-note">{t('set.prometheusHow')}</p>
          <pre className="code-block">{snippet}</pre>
          <span className="set-links">
            <button
              className="btn btn--sm"
              onClick={async () => {
                await navigator.clipboard?.writeText(snippet)
                toast({ text: t('action.copied') })
              }}
            >
              <Copy /> {t('action.copy')}
            </button>{' '}
            <a href={PROM_DOCS} target="_blank" rel="noopener" className="set-note">
              {t('set.prometheusDocs')} <ExternalLink size={12} aria-hidden="true" />
            </a>
          </span>
        </div>
      )}
    </Block>
  )
}

/** Settings › Developers › API & MCP: the two addresses an integration needs and where to read more. */
export function ApiAndMcp() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const { isAdmin } = useSession()
  const base = useBase()
  const copy = async (text: string) => {
    await navigator.clipboard?.writeText(text)
    toast({ text: t('action.copied') })
  }
  const rows: { label: string; hint: string; url: string; open?: boolean }[] = [
    { label: t('mcp.url'), hint: t('set.mcpUrlHint'), url: mcpUrl(base) },
    { label: t('set.openapiUrl'), hint: t('set.openapiUrlHint'), url: specUrl(base), open: true },
    { label: t('set.metricsUrl'), hint: t('set.metricsUrlHint'), url: metricsUrl(base) },
  ]
  return (
    <>
      <SectionHead title={t('settings.api')} intro={t('set.apiIntro')} />
      <div className="panel set-gap">
        {rows.map((r) => (
          <Row key={r.url} label={r.label} hint={r.hint}>
            <span className="set-copy set-copy--row">
              <code>{r.url}</code>
              <button type="button" className="icon-btn" aria-label={t('set.copyThing', { what: r.label })} onClick={() => copy(r.url)}>
                <Copy />
              </button>
              {r.open && (
                <a className="icon-btn" href={r.url} target="_blank" rel="noopener" aria-label={t('set.openThing', { what: r.label })}>
                  <ExternalLink />
                </a>
              )}
            </span>
          </Row>
        ))}
      </div>
      <PrometheusBlock base={base} />
      <p className="set-note set-links">
        <a href={DOCS} target="_blank" rel="noopener">
          {t('set.apiDocs')} <ExternalLink size={12} aria-hidden="true" />
        </a>
        {isAdmin && (
          <>
            {' · '}
            <Link to="/settings/api-keys">{t('set.apiMakeKey')}</Link>
          </>
        )}
      </p>
    </>
  )
}
