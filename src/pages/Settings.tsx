import {
  ArrowUpCircle,
  AlertTriangle,
  Bell,
  Bot,
  Globe,
  History,
  KeyRound,
  LayoutGrid,
  Palette,
  Radar,
  Network,
  RotateCcw,
  Send,
  ShieldCheck,
  User as UserIcon,
  ShieldAlert,
  Braces,
  KeySquare,
  Copy,
  Trash2,
  Plus,
} from 'lucide-react'
import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { encode } from 'uqr'
import { api, ApiError } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import { SCOPES, proxyKinds, type ApiKey, type AuditEntry, type DiscoveryProvider, type NotificationSettings, type Outbound, type Scope, type SessionInfo, type Settings as SettingsT, type User } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, Forbidden, PageHeader, Segmented, Skeleton, Switch } from '../components/ui'
import { useI18n, type Key, type Lang } from '../i18n'
import { Link } from '../lib/router'
import { applyTheme, getThemePref, type ThemePref } from '../lib/theme'
import { useSession } from '../session'
import { NetworkSettingsSection } from './Network'
import { UpdatesSettingsSection } from './Updates'
import { ApiAndMcp, Approvals, McpSnippets } from './SettingsApi'
import { AiSection } from './AiConnections'

type Group = 'personal' | 'monitoring' | 'security' | 'developers'
const GROUPS: Group[] = ['personal', 'monitoring', 'security', 'developers']

const SECTIONS: { id: string; group: Group; icon: typeof Bell; key: Key; admin?: boolean }[] = [
  { id: 'appearance', group: 'personal', icon: Palette, key: 'settings.general' },
  { id: 'account', group: 'personal', icon: UserIcon, key: 'settings.account' },
  // Weather lives here until the configurable Overview replaces it (navegacion.md drops the page).
  { id: 'widgets', group: 'personal', icon: LayoutGrid, key: 'settings.widgets', admin: true },
  { id: 'alerts', group: 'monitoring', icon: Bell, key: 'settings.notifications', admin: true },
  { id: 'discovery', group: 'monitoring', icon: Radar, key: 'settings.discovery', admin: true },
  { id: 'scanner', group: 'monitoring', icon: Network, key: 'settings.network', admin: true },
  { id: 'update-policy', group: 'monitoring', icon: ArrowUpCircle, key: 'settings.updates', admin: true },
  { id: 'ai', group: 'monitoring', icon: Bot, key: 'settings.ai', admin: true },
  { id: 'users', group: 'security', icon: ShieldCheck, key: 'settings.access', admin: true },
  { id: 'outbound', group: 'security', icon: Globe, key: 'settings.outbound' },
  // Pending approvals move to the Overview inbox; until it exists they stay reachable here.
  { id: 'approvals', group: 'security', icon: ShieldAlert, key: 'settings.approvals', admin: true },
  { id: 'audit', group: 'security', icon: History, key: 'settings.audit' },
  { id: 'api-keys', group: 'developers', icon: KeySquare, key: 'settings.apikeys', admin: true },
  { id: 'developers', group: 'developers', icon: Braces, key: 'settings.api' },
]

export function Settings({ section = 'appearance' }: { section?: string }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const visible = SECTIONS.filter((s) => isAdmin || !s.admin)
  const cur = SECTIONS.find((s) => s.id === section) ?? SECTIONS[0]
  const body: Record<string, ReactNode> = {
    appearance: <General />,
    account: <Account />,
    alerts: <Notifications />,
    discovery: <Discovery />,
    scanner: <NetworkSettingsSection />,
    'update-policy': <UpdatesSettingsSection />,
    widgets: <Widgets />,
    users: <Access />,
    outbound: <OutboundSection />,
    ai: <AiSection />,
    'api-keys': <ApiKeys />,
    approvals: <Approvals />,
    developers: <ApiAndMcp />,
    audit: <Audit />,
  }
  return (
    <div className="page">
      <PageHeader title={t('nav.settings')} />
      <div className="settings">
        <nav className="settings-nav" aria-label={t('nav.settings')}>
          {GROUPS.map((g) => {
            const items = visible.filter((s) => s.group === g)
            if (!items.length) return null
            return (
              <div key={g} className="settings-nav__group">
                <h2 className="settings-nav__label">{t(`settings.group.${g}`)}</h2>
                {items.map((s) => (
                  <Link key={s.id} to={`/settings/${s.id}`} aria-current={s.id === cur.id ? 'page' : undefined}>
                    <s.icon />
                    {t(s.key)}
                  </Link>
                ))}
              </div>
            )
          })}
        </nav>
        <div style={{ minWidth: 0 }}>{cur.admin && !isAdmin ? <Forbidden /> : body[cur.id]}</div>
      </div>
    </div>
  )
}

function Section({ title, intro, children }: { title: string; intro?: ReactNode; children: ReactNode }) {
  return (
    <section className="section">
      <h2>{title}</h2>
      {intro && <p>{intro}</p>}
      {children}
    </section>
  )
}

function SaveBar({ busy, dirty = true }: { busy: boolean; dirty?: boolean }) {
  const { t } = useI18n()
  return (
    <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
      <button className="btn btn--primary" disabled={busy || !dirty} aria-busy={busy}>
        {t('action.save')}
      </button>
    </div>
  )
}

function FormSkeleton() {
  return (
    <div className="panel">
      <div className="panel__body stack">
        <Skeleton w="30%" />
        <Skeleton h={36} />
        <Skeleton w="30%" />
        <Skeleton h={36} />
      </div>
    </div>
  )
}

/** Load /settings, edit one section locally, PUT it back. */
function useSettingsSection<K extends keyof SettingsT>(key: K) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<SettingsT>('/settings')
  const [draft, setDraft] = useState<SettingsT[K] | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    if (q.data && draft === null) setDraft(q.data[key])
  }, [q.data, draft, key])
  const save = async (e?: FormEvent, value = draft) => {
    e?.preventDefault()
    setBusy(true)
    try {
      const next = await api.put<SettingsT>(`/settings/${key}`, key === 'airgap' ? { enabled: value } : value)
      setQueryData('/settings', next)
      setDraft(next[key])
      invalidate('/outbound')
      invalidate('/widgets')
      toast({ text: t('settings.saved'), undo: { action: `settings.${key}`, target: key } })
    } catch (err) {
      // The server explains validation problems in plain words (e.g. a proxy header without its IP).
      toast({ text: err instanceof ApiError && err.message !== err.code ? err.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  return { q, draft, setDraft, save, busy }
}

function General() {
  const { t, lang, setLang } = useI18n()
  const { isAdmin } = useSession()
  const [theme, setTheme] = useState<ThemePref>(getThemePref)
  const s = useSettingsSection('general')
  return (
    <>
      <Section title={t('settings.appearance')} intro={t('settings.appearanceIntro')}>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('settings.theme')}</strong>
            </div>
            <Segmented<ThemePref>
              label={t('settings.theme')}
              value={theme}
              onChange={(v) => {
                applyTheme(v)
                setTheme(v)
              }}
              options={[
                { value: 'system', label: t('theme.system') },
                { value: 'dark', label: t('theme.dark') },
                { value: 'light', label: t('theme.light') },
              ]}
            />
          </div>
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('settings.language')}</strong>
            </div>
            <Segmented<Lang>
              label={t('settings.language')}
              value={lang}
              onChange={(v) => {
                setLang(v)
                void api.patch('/account', { language: v }).catch(() => {})
              }}
              options={[
                { value: 'es', label: 'Español' },
                { value: 'en', label: 'English' },
              ]}
            />
          </div>
        </div>
      </Section>
      {isAdmin && (
        <Section title={t('settings.server')} intro={t('settings.serverIntro')}>
          {!s.draft ? (
            s.q.error ? <ErrorState error={s.q.error} onRetry={s.q.reload} /> : <FormSkeleton />
          ) : (
            <form className="panel" onSubmit={s.save}>
              <div className="panel__body form-grid">
                <Field label={t('settings.publicUrl')} hint={t('settings.publicUrlHint')}>
                  {(id, d) => <input id={id} aria-describedby={d} className="input mono" value={s.draft!.publicUrl} onChange={(e) => s.setDraft({ ...s.draft!, publicUrl: e.target.value })} />}
                </Field>
                <Field label={t('settings.timezone')}>
                  {(id) => <input id={id} className="input" value={s.draft!.timezone} onChange={(e) => s.setDraft({ ...s.draft!, timezone: e.target.value })} />}
                </Field>
                <Field label={t('settings.selfCheck')} hint={t('settings.selfCheckHint')} className="span-2">
                  {(id, d) => <input id={id} aria-describedby={d} className="input mono" placeholder="192.168.1.1:53" value={s.draft!.selfCheckTarget ?? ''} onChange={(e) => s.setDraft({ ...s.draft!, selfCheckTarget: e.target.value })} />}
                </Field>
              </div>
              <SaveBar busy={s.busy} />
            </form>
          )}
        </Section>
      )}
    </>
  )
}

function Qr({ text }: { text: string }) {
  const { data, size } = encode(text, { border: 2, ecc: 'M' })
  let d = ''
  data.forEach((row, y) => row.forEach((on, x) => on && (d += `M${x},${y}h1v1h-1z`)))
  return (
    <svg viewBox={`0 0 ${size} ${size}`} width={176} height={176} role="img" aria-label="QR" style={{ background: '#fff', borderRadius: 8 }}>
      <path d={d} fill="#000" shapeRendering="crispEdges" />
    </svg>
  )
}

function Account() {
  const { t, fmt } = useI18n()
  const { user, refresh } = useSession()
  const { toast } = useFeedback()
  const sessions = useQuery<SessionInfo[]>('/account/sessions')
  const [pw, setPw] = useState({ current: '', next: '' })
  const [pwErr, setPwErr] = useState('')
  const [totp, setTotp] = useState<{ secret: string; uri: string } | null>(null)
  const [code, setCode] = useState('')
  const [codeErr, setCodeErr] = useState('')
  const [offPw, setOffPw] = useState<string | null>(null)
  const [offErr, setOffErr] = useState('')

  const changePw = async (e: FormEvent) => {
    e.preventDefault()
    if (pw.next.length < 10) return setPwErr(t('setup.pwShort'))
    try {
      await api.post('/account/password', pw)
      setPw({ current: '', next: '' })
      setPwErr('')
      toast({ text: t('account.pwChanged') })
    } catch (err) {
      setPwErr(err instanceof ApiError && err.code === 'invalid_password' ? t('account.pwWrong') : t('error.generic.title'))
    }
  }
  const confirmTotp = async (e: FormEvent) => {
    e.preventDefault()
    try {
      await api.post('/account/totp/confirm', { code })
      setTotp(null)
      setCode('')
      await refresh()
      toast({ text: t('account.totpOn') })
    } catch {
      setCodeErr(t('account.totpWrong'))
    }
  }
  // Turning the second step off asks for the password, as the server does.
  const disableTotp = async (e: FormEvent) => {
    e.preventDefault()
    try {
      await api.post('/account/totp/disable', { password: offPw })
      setOffPw(null)
      setOffErr('')
      await refresh()
    } catch (err) {
      setOffErr(err instanceof ApiError && err.code === 'invalid_credentials' ? t('account.pwWrong') : t('error.generic.title'))
    }
  }
  const revoke = async (s: SessionInfo) => {
    await api.del(`/account/sessions/${s.id}`)
    sessions.reload()
    toast({ text: t('account.sessionClosed') })
  }

  return (
    <>
      <Section title={t('account.password')}>
        <form className="panel" onSubmit={changePw}>
          <div className="panel__body form-grid">
            <input type="text" autoComplete="username" value={user.username} readOnly hidden />
            <Field label={t('account.current')}>
              {(id) => <input id={id} type="password" autoComplete="current-password" className="input" value={pw.current} onChange={(e) => setPw({ ...pw, current: e.target.value })} />}
            </Field>
            <Field label={t('account.new')} hint={t('setup.pwHint')} error={pwErr}>
              {(id, d) => <input id={id} aria-describedby={d} type="password" autoComplete="new-password" className="input" value={pw.next} onChange={(e) => setPw({ ...pw, next: e.target.value })} />}
            </Field>
          </div>
          <SaveBar busy={false} dirty={!!pw.current && !!pw.next} />
        </form>
      </Section>
      <Section title={t('account.totp')} intro={t('account.totpIntro')}>
        <div className="panel">
          {!totp ? (
            <>
              <div className="setting-row">
                <div className="setting-row__text">
                  <strong>{user.totp ? t('account.totpActive') : t('account.totpInactive')}</strong>
                </div>
                {user.totp ? (
                  offPw === null && (
                    <button className="btn" onClick={() => setOffPw('')}>
                      {t('account.totpOff')}
                    </button>
                  )
                ) : (
                  <button className="btn btn--primary" onClick={async () => setTotp(await api.post('/account/totp/begin'))}>
                    <KeyRound /> {t('account.totpSetup')}
                  </button>
                )}
              </div>
              {user.totp && offPw !== null && (
                <form className="panel__body stack" onSubmit={disableTotp}>
                  <p className="muted">{t('account.totpOffBody')}</p>
                  <Field label={t('account.current')} error={offErr}>
                    {(id, d) => <input id={id} aria-describedby={d} type="password" autoComplete="current-password" className="input" autoFocus value={offPw} onChange={(e) => setOffPw(e.target.value)} />}
                  </Field>
                  <div className="row">
                    <button type="button" className="btn btn--ghost" onClick={() => (setOffPw(null), setOffErr(''))}>
                      {t('action.cancel')}
                    </button>
                    <button className="btn btn--danger" disabled={!offPw}>
                      {t('account.totpOff')}
                    </button>
                  </div>
                </form>
              )}
            </>
          ) : (
            <form className="panel__body row" style={{ alignItems: 'flex-start', gap: 'var(--s-6)', flexWrap: 'wrap' }} onSubmit={confirmTotp}>
              <Qr text={totp.uri} />
              <div className="stack" style={{ flex: 1, minWidth: 220 }}>
                <p className="muted">{t('account.totpScan')}</p>
                <div className="code-block">{totp.secret.replace(/(.{4})/g, '$1 ').trim()}</div>
                <Field label={t('account.totpCode')} error={codeErr}>
                  {(id, d) => <input id={id} aria-describedby={d} className="input num" inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ''))} />}
                </Field>
                <div className="row">
                  <button type="button" className="btn btn--ghost" onClick={() => setTotp(null)}>
                    {t('action.cancel')}
                  </button>
                  <button className="btn btn--primary" disabled={code.length !== 6}>
                    {t('account.totpEnable')}
                  </button>
                </div>
              </div>
            </form>
          )}
        </div>
      </Section>
      <Section title={t('account.sessions')} intro={t('account.sessionsIntro')}>
        <div className="panel table-wrap">
          {sessions.error ? (
            <ErrorState error={sessions.error} onRetry={sessions.reload} />
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>{t('account.device')}</th>
                  <th>IP</th>
                  <th>{t('account.lastSeen')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {(sessions.data ?? []).map((s) => (
                  <tr key={s.id}>
                    <td>
                      {s.userAgent} {s.current && <span className="badge badge--accent">{t('account.thisDevice')}</span>}
                    </td>
                    <td className="mono">{s.ip}</td>
                    <td className="num">{fmt.rel(s.lastSeen)}</td>
                    <td style={{ textAlign: 'right' }}>
                      {!s.current && (
                        <button className="btn btn--sm btn--ghost" onClick={() => revoke(s)}>
                          {t('account.closeSession')}
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
                {!sessions.data &&
                  [0, 1].map((i) => (
                    <tr key={i}>
                      <td colSpan={4}>
                        <Skeleton />
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          )}
        </div>
      </Section>
    </>
  )
}

function Notifications() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<NotificationSettings>('/settings/notifications')
  const [d, setD] = useState<NotificationSettings | null>(null)
  const [busy, setBusy] = useState(false)
  useEffect(() => {
    if (q.data && !d) setD(q.data)
  }, [q.data, d])
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!d) return <FormSkeleton />

  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    try {
      const next = await api.put<NotificationSettings>('/settings/notifications', d)
      setQueryData('/settings/notifications', next)
      setD(next)
      invalidate('/outbound')
      toast({ text: t('settings.saved'), undo: { action: 'settings.notifications', target: 'avisos' } })
    } catch (err) {
      // E.g. a new ntfy server without retyping its token.
      toast({ text: err instanceof ApiError && err.message !== err.code ? err.message : t('error.generic.title'), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const test = async (channel: string) => {
    try {
      await api.post('/settings/notifications/test', { channel })
      toast({ text: t('notif.testSent') })
    } catch (err) {
      toast({ text: t('notif.testFailed', { why: err instanceof ApiError ? err.message : '' }), tone: 'error' })
    }
  }

  return (
    <form onSubmit={save}>
      <Section title="ntfy" intro={t('notif.ntfyIntro')}>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('notif.ntfyEnable')}</strong>
              <span>{t('notif.ntfyEnableHint')}</span>
            </div>
            <Switch checked={d.ntfy.enabled} onChange={(v) => setD({ ...d, ntfy: { ...d.ntfy, enabled: v } })} label={t('notif.ntfyEnable')} />
          </div>
          <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('notif.server')} hint={t('notif.serverHint')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input mono" value={d.ntfy.server} onChange={(e) => setD({ ...d, ntfy: { ...d.ntfy, server: e.target.value } })} />}
            </Field>
            <Field label={t('notif.topic')} hint={t('notif.topicHint')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input mono" value={d.ntfy.topic} onChange={(e) => setD({ ...d, ntfy: { ...d.ntfy, topic: e.target.value } })} />}
            </Field>
            <Field label={t('notif.token')} hint={d.ntfy.hasToken ? t('notif.tokenSaved') : t('notif.tokenHint')}>
              {(id, h) => (
                <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={d.ntfy.hasToken ? '••••••••' : 'tk_…'} value={d.ntfy.token ?? ''} onChange={(e) => setD({ ...d, ntfy: { ...d.ntfy, token: e.target.value } })} />
              )}
            </Field>
            <Field label={t('notif.click')} hint={t('notif.clickHint')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input mono" value={d.ntfy.clickBaseUrl} onChange={(e) => setD({ ...d, ntfy: { ...d.ntfy, clickBaseUrl: e.target.value } })} />}
            </Field>
          </div>
          <div className="panel__foot row">
            <span className="faint" style={{ fontSize: 'var(--text-sm)', flex: 1 }}>
              {t('notif.priorities')}
            </span>
            <button type="button" className="btn btn--sm" onClick={() => test('ntfy')}>
              <Send /> {t('notif.test')}
            </button>
          </div>
        </div>
      </Section>
      <Section title={t('notif.webhook')} intro={t('notif.webhookIntro')}>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('notif.webhookEnable')}</strong>
            </div>
            <Switch checked={d.webhook.enabled} onChange={(v) => setD({ ...d, webhook: { ...d.webhook, enabled: v } })} label={t('notif.webhookEnable')} />
          </div>
          <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label="URL">
              {(id) => <input id={id} className="input mono" value={d.webhook.url} onChange={(e) => setD({ ...d, webhook: { ...d.webhook, url: e.target.value } })} placeholder="https://" />}
            </Field>
            <Field label={t('notif.secret')} hint={d.webhook.hasSecret ? t('notif.tokenSaved') : t('notif.secretHint')}>
              {(id, h) => <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" value={d.webhook.secret ?? ''} onChange={(e) => setD({ ...d, webhook: { ...d.webhook, secret: e.target.value } })} />}
            </Field>
          </div>
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('notif.includeLogs')}</strong>
              <span>{t('notif.includeLogsHint')}</span>
            </div>
            <input
              type="number"
              min={0}
              max={200}
              className="input num"
              style={{ width: 88 }}
              aria-label={t('notif.logLines')}
              value={d.webhook.logLines ?? 30}
              onChange={(e) => setD({ ...d, webhook: { ...d.webhook, logLines: Number(e.target.value) } })}
            />
            <Switch checked={d.webhook.includeLogs ?? true} onChange={(v) => setD({ ...d, webhook: { ...d.webhook, includeLogs: v } })} label={t('notif.includeLogs')} />
          </div>
          <details className="panel__body" style={{ borderTop: '1px solid var(--line)' }}>
            <summary className="muted" style={{ cursor: 'pointer' }}>{t('notif.payloadExample')}</summary>
            <pre className="code-block" style={{ marginTop: 'var(--s-3)' }}>{WEBHOOK_EXAMPLE}</pre>
          </details>
          <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
            <button type="button" className="btn btn--sm" onClick={() => test('webhook')}>
              <Send /> {t('notif.test')}
            </button>
          </div>
        </div>
      </Section>
      <Section title={t('notif.shoutrrr')} intro={t('notif.shoutrrrIntro')}>
        <div className="panel">
          {d.shoutrrr.length === 0 && (
            <div className="panel__body">
              <span className="muted">{t('notif.shoutrrrEmpty')}</span>
            </div>
          )}
          {d.shoutrrr.map((c, i) => {
            const set = (patch: Partial<typeof c>) => setD({ ...d, shoutrrr: d.shoutrrr.map((x, j) => (j === i ? { ...x, ...patch } : x)) })
            return (
              <div key={c.id || `new-${i}`} className="panel__body form-grid" style={i ? { borderTop: '1px solid var(--line)' } : undefined}>
                <Field label={t('notif.shoutrrrName')}>
                  {(id) => <input id={id} className="input" value={c.name} onChange={(e) => set({ name: e.target.value })} />}
                </Field>
                <Field label={t('notif.shoutrrrUrl')} hint={c.id ? t('notif.shoutrrrUrlSaved', { scheme: c.scheme ?? '' }) : t('notif.shoutrrrUrlHint')}>
                  {(id, h) => (
                    <input
                      id={id}
                      aria-describedby={h}
                      type="password"
                      autoComplete="off"
                      className="input mono"
                      placeholder={c.id ? '••••••••' : 'telegram://token@telegram?chats=…'}
                      value={c.url ?? ''}
                      onChange={(e) => set({ url: e.target.value })}
                    />
                  )}
                </Field>
                <div className="row" style={{ justifyContent: 'space-between' }}>
                  <div className="row">
                    <Switch checked={c.enabled} onChange={(v) => set({ enabled: v })} label={t('notif.shoutrrrEnable')} />
                    <span style={{ whiteSpace: 'nowrap' }}>{t('notif.shoutrrrEnable')}</span>
                  </div>
                  <div className="row">
                    <button type="button" className="btn btn--sm" disabled={!c.id} title={c.id ? undefined : t('notif.shoutrrrSaveFirst')} onClick={() => test(`shoutrrr:${c.id}`)}>
                      <Send /> {t('notif.test')}
                    </button>
                    <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, shoutrrr: d.shoutrrr.filter((_, j) => j !== i) })}>
                      <Trash2 /> {t('notif.shoutrrrRemove')}
                    </button>
                  </div>
                </div>
              </div>
            )
          })}
          <div className="panel__body" style={d.shoutrrr.length ? { borderTop: '1px solid var(--line)' } : undefined}>
            <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, shoutrrr: [...d.shoutrrr, { id: '', name: '', enabled: true }] })}>
              <Plus /> {t('notif.shoutrrrAdd')}
            </button>
          </div>
        </div>
      </Section>
      <Section title={t('notif.heartbeat')} intro={t('notif.heartbeatIntro')}>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('notif.heartbeatEnable')}</strong>
            </div>
            <Switch checked={d.heartbeat.enabled} onChange={(v) => setD({ ...d, heartbeat: { ...d.heartbeat, enabled: v } })} label={t('notif.heartbeatEnable')} />
          </div>
          <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('notif.heartbeatUrl')}>
              {(id) => <input id={id} className="input mono" value={d.heartbeat.url} onChange={(e) => setD({ ...d, heartbeat: { ...d.heartbeat, url: e.target.value } })} />}
            </Field>
            <Field label={t('monitor.f.interval')} hint={t('unit.secondsHint')}>
              {(id, h) => <input id={id} aria-describedby={h} type="number" min={30} className="input num" value={d.heartbeat.interval} onChange={(e) => setD({ ...d, heartbeat: { ...d.heartbeat, interval: Number(e.target.value) } })} />}
            </Field>
          </div>
        </div>
      </Section>
      <div className="row" style={{ justifyContent: 'flex-end' }}>
        <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
          {t('action.save')}
        </button>
      </div>
    </form>
  )
}

function Discovery() {
  const { t, fmt } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<DiscoveryProvider[]>('/discovery/providers')
  const update = async (p: DiscoveryProvider, patch: ProviderPatch) => {
    try {
      await api.put(`/discovery/providers/${p.kind}`, { enabled: p.enabled, endpoint: p.endpoint, ...patch })
      q.reload()
      toast({ text: t('settings.saved') })
    } catch {
      toast({ text: t('error.generic.title'), tone: 'error' })
    }
  }
  const isProxy = (p: DiscoveryProvider) => (proxyKinds as string[]).includes(p.kind)
  const rows = (list: DiscoveryProvider[]) => (
    <div className="panel">
      {list.map((p) => (
        <ProviderRow key={p.kind} p={p} onSave={(patch) => update(p, patch)} fmtRel={fmt.rel} />
      ))}
    </div>
  )
  const body = (pick: (p: DiscoveryProvider) => boolean) =>
    q.error ? <ErrorState error={q.error} onRetry={q.reload} /> : !q.data ? <FormSkeleton /> : rows(q.data.filter(pick))
  return (
    <>
      <Section title={t('settings.discovery')} intro={t('discovery.intro')}>
        {body((p) => !isProxy(p))}
        <div className="row" style={{ marginTop: 'var(--s-3)' }}>
          <button
            className="btn"
            onClick={async () => {
              await api.post('/discovery/scan')
              invalidate('/discovered')
              q.reload()
              toast({ text: t('discovery.scanStarted') })
            }}
          >
            <Radar /> {t('discovery.scanNow')}
          </button>
        </div>
      </Section>
      <Section title={t('discovery.proxies')} intro={t('discovery.proxiesIntro')}>
        {body(isProxy)}
      </Section>
      <Section title={t('discovery.labels')} intro={t('discovery.labelsIntro')}>
        <pre className="code-block">{`services:
  jellyfin:
    image: jellyfin/jellyfin
    labels:
      farranest.name: "Jellyfin"
      farranest.group: "Multimedia"
      farranest.icon: "jellyfin"
      farranest.url: "https://jellyfin.home.arpa"
      # farranest.enable: "false"  → ${t('discovery.labelsIgnore')}`}</pre>
      </Section>
    </>
  )
}

type ProviderPatch = Partial<Pick<DiscoveryProvider, 'enabled' | 'endpoint' | 'user'>> & { secret?: string }

// Label adapters read Docker, so they have no address of their own.
const fromLabels = (kind: string) => kind === 'caddy-labels' || kind === 'traefik-labels'

function ProviderRow({ p, onSave, fmtRel }: { p: DiscoveryProvider; onSave: (patch: ProviderPatch) => void; fmtRel: (s: string | null) => string }) {
  const { t } = useI18n()
  const [endpoint, setEndpoint] = useState(p.endpoint)
  const [user, setUser] = useState(p.user ?? '')
  const [secret, setSecret] = useState('')
  const fixed: Record<string, string> = { docker: 'Docker', systemd: 'systemd', caddyfile: 'Caddyfile', npm: 'Nginx Proxy Manager' }
  const name = fixed[p.kind] ?? t(`discovery.kind.${p.kind}` as Key)
  return (
    <div className="setting-row" style={{ flexWrap: 'wrap' }}>
      <div className="setting-row__text" style={{ minWidth: 200 }}>
        <strong className="row">
          <span className="dot" data-status={p.status === 'ok' ? 'up' : p.status === 'error' ? 'down' : 'unknown'} aria-hidden="true" />
          {name}
        </strong>
        <span>
          {p.status === 'off'
            ? fromLabels(p.kind)
              ? t('discovery.fromLabels')
              : t('discovery.off')
            : p.status === 'error'
              ? p.error ?? t('discovery.error')
              : t('discovery.ok', { n: p.found, when: fmtRel(p.lastRun) })}
        </span>
      </div>
      {!fromLabels(p.kind) && (
        <input
          className="input mono"
          style={{ width: 240, flex: '0 1 240px' }}
          value={endpoint}
          placeholder={p.kind === 'traefik-api' ? 'http://traefik:8080' : p.kind === 'npm' ? 'http://npm:81' : undefined}
          aria-label={t('discovery.endpoint', { name })}
          onChange={(e) => setEndpoint(e.target.value)}
          onBlur={() => endpoint !== p.endpoint && onSave({ endpoint })}
        />
      )}
      {p.kind === 'npm' && (
        <>
          <input className="input" style={{ width: 180, flex: '0 1 180px' }} value={user} autoComplete="off" aria-label={t('discovery.user', { name })} placeholder="admin@example.com" onChange={(e) => setUser(e.target.value)} onBlur={() => user !== (p.user ?? '') && onSave({ endpoint, user })} />
          <input
            className="input"
            type="password"
            style={{ width: 180, flex: '0 1 180px' }}
            value={secret}
            autoComplete="new-password"
            aria-label={t('discovery.secret', { name })}
            placeholder={p.hasSecret ? t('discovery.secretKept') : '••••••••'}
            onChange={(e) => setSecret(e.target.value)}
            onBlur={() => {
              if (secret) {
                onSave({ endpoint, secret })
                setSecret('')
              }
            }}
          />
        </>
      )}
      <Switch checked={p.enabled} onChange={(v) => onSave({ enabled: v, endpoint })} label={t('discovery.enable', { name })} />
    </div>
  )
}

function Widgets() {
  return <WeatherSettings />
}

function WeatherSettings() {
  const { t } = useI18n()
  const s = useSettingsSection('weather')
  if (s.q.error) return <ErrorState error={s.q.error} onRetry={s.q.reload} />
  if (!s.draft) return <FormSkeleton />
  const w = s.draft
  return (
    <Section title={t('widget.weather')} intro={t('widgets.weatherIntro')}>
      <form className="panel" onSubmit={s.save}>
        <div className="setting-row">
          <div className="setting-row__text">
            <strong>{t('widgets.weatherEnable')}</strong>
            <span>{t('widgets.weatherHint')}</span>
          </div>
          <Switch checked={w.enabled} onChange={(v) => s.setDraft({ ...w, enabled: v })} label={t('widgets.weatherEnable')} />
        </div>
        <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
          <Field label={t('widgets.place')}>
            {(id) => <input id={id} className="input" value={w.label} onChange={(e) => s.setDraft({ ...w, label: e.target.value })} />}
          </Field>
          <Field label={t('widgets.units')}>
            {(id) => (
              <select id={id} className="select" value={w.units} onChange={(e) => s.setDraft({ ...w, units: e.target.value as 'metric' | 'imperial' })}>
                <option value="metric">°C · km/h</option>
                <option value="imperial">°F · mph</option>
              </select>
            )}
          </Field>
          <Field label={t('widgets.lat')}>
            {(id) => <input id={id} type="number" step="0.01" className="input num" value={w.latitude} onChange={(e) => s.setDraft({ ...w, latitude: Number(e.target.value) })} />}
          </Field>
          <Field label={t('widgets.lon')}>
            {(id) => <input id={id} type="number" step="0.01" className="input num" value={w.longitude} onChange={(e) => s.setDraft({ ...w, longitude: Number(e.target.value) })} />}
          </Field>
        </div>
        <SaveBar busy={s.busy} />
      </form>
    </Section>
  )
}

function Access() {
  const { t } = useI18n()
  const s = useSettingsSection('auth')
  const users = useQuery<User[]>('/users')
  if (s.q.error) return <ErrorState error={s.q.error} onRetry={s.q.reload} />
  if (!s.draft) return <FormSkeleton />
  const a = s.draft
  return (
    <form onSubmit={s.save}>
      <Section title="OIDC" intro={t('access.oidcIntro')}>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('access.oidcEnable')}</strong>
            </div>
            <Switch checked={a.oidc.enabled} onChange={(v) => s.setDraft({ ...a, oidc: { ...a.oidc, enabled: v } })} label={t('access.oidcEnable')} />
          </div>
          <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('access.issuer')} className="span-2">
              {(id) => <input id={id} className="input mono" placeholder="https://auth.home.arpa/application/o/farranest/" value={a.oidc.issuer} onChange={(e) => s.setDraft({ ...a, oidc: { ...a.oidc, issuer: e.target.value } })} />}
            </Field>
            <Field label="Client ID">
              {(id) => <input id={id} className="input mono" value={a.oidc.clientId} onChange={(e) => s.setDraft({ ...a, oidc: { ...a.oidc, clientId: e.target.value } })} />}
            </Field>
            <Field label="Client secret" hint={a.oidc.hasSecret ? t('notif.tokenSaved') : undefined}>
              {(id, h) => <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" value={a.oidc.secret ?? ''} onChange={(e) => s.setDraft({ ...a, oidc: { ...a.oidc, secret: e.target.value } })} />}
            </Field>
          </div>
        </div>
      </Section>
      <Section title={t('access.proxy')} intro={t('access.proxyIntro')}>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('access.proxyEnable')}</strong>
            </div>
            <Switch checked={a.proxy.enabled} onChange={(v) => s.setDraft({ ...a, proxy: { ...a.proxy, enabled: v } })} label={t('access.proxyEnable')} />
          </div>
          <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('access.header')}>
              {(id) => <input id={id} className="input mono" value={a.proxy.header} onChange={(e) => s.setDraft({ ...a, proxy: { ...a.proxy, header: e.target.value } })} />}
            </Field>
            <Field label={t('access.trustedIp')} hint={t('access.trustedIpHint')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input mono" placeholder="172.20.0.2" value={a.proxy.trustedIp} onChange={(e) => s.setDraft({ ...a, proxy: { ...a.proxy, trustedIp: e.target.value } })} />}
            </Field>
          </div>
          {a.proxy.enabled && !a.proxy.trustedIp && (
            <div className="panel__foot">
              <div className="callout" data-tone="error">
                <AlertTriangle /> {t('access.trustedIpMissing')}
              </div>
            </div>
          )}
        </div>
      </Section>
      <div className="row" style={{ justifyContent: 'flex-end', marginBottom: 'var(--s-6)' }}>
        <button className="btn btn--primary" disabled={s.busy || (a.proxy.enabled && !a.proxy.trustedIp)}>
          {t('action.save')}
        </button>
      </div>
      <Section title={t('access.users')} intro={t('access.usersIntro')}>
        <div className="panel table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th>{t('access.user')}</th>
                <th>{t('access.role')}</th>
                <th>{t('apikeys.scopes')}</th>
                <th>TOTP</th>
              </tr>
            </thead>
            <tbody>
              {(users.data ?? []).map((u) => (
                <tr key={u.id}>
                  <td>{u.username}</td>
                  <td>{u.role === 'admin' ? t('role.admin') : t('role.viewer')}</td>
                  <td>
                    <ScopeList scopes={u.scopes ?? (u.role === 'admin' ? [...SCOPES] : ['read'])} />
                  </td>
                  <td>{u.totp ? t('common.on') : t('common.off')}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Section>
    </form>
  )
}

function OutboundSection() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { confirm } = useFeedback()
  const q = useQuery<Outbound[]>('/outbound')
  const s = useSettingsSection('airgap')
  const toggle = async (v: boolean) => {
    if (v) {
      const ok = await confirm({ title: t('outbound.airgapTitle'), body: t('outbound.airgapBody'), action: t('outbound.airgapOn') })
      if (!ok) return
    }
    s.setDraft(v)
    await s.save(undefined, v)
  }
  return (
    <>
      <Section title={t('settings.outbound')} intro={t('outbound.intro')}>
        <div className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('outbound.airgap')}</strong>
              <span>{t('outbound.airgapHint')}</span>
            </div>
            {s.draft !== null && <Switch checked={!!s.draft} disabled={!isAdmin || s.busy} onChange={toggle} label={t('outbound.airgap')} />}
          </div>
        </div>
        <div className="panel table-wrap">
          {q.error ? (
            <ErrorState error={q.error} onRetry={q.reload} />
          ) : q.data?.length === 0 ? (
            <EmptyState icon={<Globe />} title={t('outbound.emptyTitle')} body={t('outbound.emptyBody')} />
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>{t('outbound.dest')}</th>
                  <th>{t('outbound.purpose')}</th>
                  <th>{t('outbound.route')}</th>
                  <th>{t('outbound.state')}</th>
                  <th>{t('outbound.last')}</th>
                </tr>
              </thead>
              <tbody>
                {(q.data ?? []).map((o) => (
                  <tr key={o.id}>
                    <td className="mono">{o.destination}</td>
                    <td>
                      {o.purpose}
                      <div className="faint">
                        {o.module} · {o.optional ? t('outbound.optional') : t('outbound.required')}
                      </div>
                    </td>
                    <td className="mono">{o.proxy ? t('outbound.viaProxy', { p: o.proxy }) : t('outbound.direct')}</td>
                    <td>
                      {o.blockedByAirgap && o.enabled ? (
                        <span className="badge">{t('outbound.blocked')}</span>
                      ) : o.enabled ? (
                        <span className="badge badge--accent">{t('outbound.active')}</span>
                      ) : (
                        <span className="badge">{t('common.off')}</span>
                      )}
                    </td>
                    <td className="num">{o.lastContact ? fmt.rel(o.lastContact) : t('outbound.never')}</td>
                  </tr>
                ))}
                {!q.data &&
                  [0, 1, 2].map((i) => (
                    <tr key={i}>
                      <td colSpan={5}>
                        <Skeleton />
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          )}
        </div>
        <p className="faint" style={{ fontSize: 'var(--text-sm)', marginTop: 'var(--s-3)' }}>
          {t('outbound.proxyNote')} {t('outbound.footer')}
        </p>
      </Section>
    </>
  )
}

function Audit() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { confirm, toast } = useFeedback()
  const q = useQuery<AuditEntry[]>('/audit?limit=100')
  const undo = async (e: AuditEntry) => {
    const ok = await confirm({ title: t('audit.undoTitle'), body: t('audit.undoBody', { what: e.summary }), action: t('action.undo') })
    if (!ok) return
    try {
      await api.post(`/audit/${e.id}/undo`)
      ;['/audit', '/services', '/monitors', '/discovered', '/maintenance', '/settings', '/uptime'].forEach((k) => invalidate(k))
      toast({ text: t('toast.undone') })
    } catch (err) {
      // E.g. an older settings change while a newer one is still in place.
      toast({ text: err instanceof ApiError && err.code === 'superseded' ? err.message : t('toast.undoFailed'), tone: 'error' })
    }
  }
  return (
    <Section title={t('settings.audit')} intro={t('audit.intro')}>
      <div className="panel">
        {q.error ? (
          <ErrorState error={q.error} onRetry={q.reload} />
        ) : !q.data ? (
          <div className="panel__body stack">
            <Skeleton />
            <Skeleton />
            <Skeleton />
          </div>
        ) : q.data.length === 0 ? (
          <EmptyState icon={<History />} title={t('audit.emptyTitle')} body={t('audit.emptyBody')} />
        ) : (
          <ul className="events">
            {q.data.map((e) => (
              <li key={e.id} style={{ gridTemplateColumns: 'minmax(0,1fr) auto' }}>
                <div style={{ minWidth: 0 }}>
                  <div style={{ textDecoration: e.undoneAt ? 'line-through' : undefined }}>
                    <strong style={{ fontWeight: 500 }}>{e.actor.replace(/^key:/, '')}</strong>{' '}
                    {(e.actorKind === 'apikey' || e.actor.startsWith('key:')) && <span className="badge badge--accent">{t('audit.viaKey')}</span>} · {e.summary}
                  </div>
                  <div className="faint">
                    <span className="mono">{e.action}</span> · {fmt.dateTime(e.at)}
                    {e.undoneAt && ` · ${t('audit.undone', { when: fmt.rel(e.undoneAt) })}`}
                  </div>
                </div>
                {isAdmin && e.undoable && !e.undoneAt && (
                  <button className="btn btn--sm btn--ghost" onClick={() => undo(e)}>
                    <RotateCcw /> {t('action.undo')}
                  </button>
                )}
              </li>
            ))}
          </ul>
        )}
      </div>
    </Section>
  )
}

const WEBHOOK_EXAMPLE = `{
  "version": 1,
  "event": "alert.opened",
  "alertId": 42,
  "kind": "restart_loop",
  "severity": "critical",
  "status": "down",
  "since": "2026-11-27T18:02:11Z",
  "service": { "id": 9, "name": "Paperless-ngx", "url": "https://papeles.home.arpa" },
  "monitor": { "id": 31, "name": "Paperless-ngx (contenedor)", "type": "docker", "target": "paperless" },
  "summary": "El contenedor se ha reiniciado 4 veces en 10 minutos",
  "lastChecks": [{ "t": 1764266531000, "status": "down", "latency": null, "message": "restarting" }],
  "logTail": ["…"],
  "untrusted": ["logTail", "lastChecks[].message", "service.name", "monitor.target"],
  "links": {
    "alert": "https://farranest.home.arpa/api/v1/incidents/42",
    "logs": "https://farranest.home.arpa/api/v1/containers/paperless/logs?lines=200",
    "ui": "https://farranest.home.arpa/#/uptime/31"
  }
}`

function ScopeList({ scopes }: { scopes: Scope[] }) {
  const { t } = useI18n()
  return (
    <span className="row" style={{ flexWrap: 'wrap', gap: 4 }}>
      {scopes.map((sc) => (
        <span key={sc} className={`badge${sc === 'destructive' || sc === 'admin' ? ' badge--accent' : ''}`} title={t(`scope.${sc}.hint`)}>
          {t(`scope.${sc}`)}
        </span>
      ))}
    </span>
  )
}

/** Presets an agent usually needs; restart and destructive are never combined in a preset. */
const PRESETS: { key: 'apikeys.preset.reader' | 'apikeys.preset.operator' | 'apikeys.preset.updater'; scopes: Scope[] }[] = [
  { key: 'apikeys.preset.reader', scopes: ['read', 'logs'] },
  { key: 'apikeys.preset.operator', scopes: ['read', 'logs', 'restart'] },
  { key: 'apikeys.preset.updater', scopes: ['read', 'logs', 'update'] },
]

function ApiKeys() {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const q = useQuery<ApiKey[]>('/apikeys')
  const [creating, setCreating] = useState(false)
  const [name, setName] = useState('')
  const [scopes, setScopes] = useState<Scope[]>(['read', 'logs'])
  const [expires, setExpires] = useState('')
  const [both, setBoth] = useState(false)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [token, setToken] = useState<{ name: string; token: string } | null>(null)
  const conflict = scopes.includes('restart') && scopes.includes('destructive')

  const toggle = (sc: Scope) => setScopes((cur) => (cur.includes(sc) ? cur.filter((x) => x !== sc) : SCOPES.filter((x) => x === sc || cur.includes(x))))

  const create = async (e: FormEvent) => {
    e.preventDefault()
    if (!name.trim()) return setErr(t('form.required'))
    if (!scopes.length) return setErr(t('apikeys.noScopes'))
    if (conflict && !both) return setErr(t('apikeys.conflictUnconfirmed'))
    setBusy(true)
    setErr('')
    try {
      const res = await api.post<{ key: ApiKey; token: string }>('/apikeys', {
        name: name.trim(),
        scopes,
        expiresAt: expires ? new Date(expires).toISOString() : undefined,
        allowRestartWithDestructive: conflict ? true : undefined,
      })
      setToken({ name: res.key.name, token: res.token })
      setCreating(false)
      setName('')
      setScopes(['read', 'logs'])
      setBoth(false)
      setExpires('')
      q.reload()
      invalidate('/audit')
    } catch (er) {
      setErr(er instanceof ApiError && er.message !== er.code ? er.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }

  const revoke = async (k: ApiKey) => {
    const ok = await confirm({ title: t('apikeys.revokeTitle', { name: k.name }), body: t('apikeys.revokeBody'), action: t('apikeys.revoke'), danger: true })
    if (!ok) return
    try {
      await api.del(`/apikeys/${k.id}`)
      q.reload()
      toast({ text: t('apikeys.revoked', { name: k.name }) })
    } catch {
      toast({ text: t('error.generic.title'), tone: 'error' })
    }
  }

  const copy = async (text: string) => {
    await navigator.clipboard?.writeText(text)
    toast({ text: t('action.copied') })
  }

  return (
    <>
      <Section title={t('settings.apikeys')} intro={t('apikeys.intro')}>
        {token && (
          <div className="panel" style={{ marginBottom: 'var(--s-4)', borderColor: 'var(--accent)' }}>
            <div className="panel__body stack" style={{ gap: 'var(--s-3)' }}>
              <strong>{t('apikeys.tokenTitle', { name: token.name })}</strong>
              <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
                {t('apikeys.tokenOnce')}
              </p>
              <div className="code-block">{token.token}</div>
              <div className="row">
                <button className="btn btn--sm" onClick={() => copy(token.token)}>
                  <Copy /> {t('action.copy')}
                </button>
                <button className="btn btn--sm btn--ghost" onClick={() => setToken(null)}>
                  {t('apikeys.tokenSaved')}
                </button>
              </div>
              <pre className="code-block">{`curl -H "Authorization: Bearer ${token.token.slice(0, 14)}…" \\\n  ${window.location.origin}/api/v1/uptime/summary`}</pre>
              <strong style={{ marginTop: 'var(--s-2)' }}>{t('mcp.connectWithKey')}</strong>
              <McpSnippets token={token.token} />
            </div>
          </div>
        )}
        {creating ? (
          <form className="panel" style={{ marginBottom: 'var(--s-4)' }} onSubmit={create} noValidate>
            <div className="panel__header">
              <h3 className="panel__title">{t('apikeys.new')}</h3>
            </div>
            <div className="panel__body stack">
              <div className="form-grid">
                <Field label={t('form.name')} hint={t('apikeys.nameHint')}>
                  {(id, d) => <input id={id} aria-describedby={d} className="input" value={name} onChange={(e) => setName(e.target.value)} autoFocus placeholder="hermes" />}
                </Field>
                <Field label={t('apikeys.expires')} hint={t('apikeys.expiresHint')}>
                  {(id, d) => <input id={id} aria-describedby={d} type="date" className="input num" value={expires} onChange={(e) => setExpires(e.target.value)} />}
                </Field>
              </div>
              <div className="field">
                <span className="field__label">{t('apikeys.presets')}</span>
                <div className="row" style={{ flexWrap: 'wrap' }}>
                  {PRESETS.map((p) => (
                    <button type="button" key={p.key} className="btn btn--sm" onClick={() => setScopes(p.scopes)}>
                      {t(p.key)}
                    </button>
                  ))}
                </div>
              </div>
              <fieldset className="field" style={{ border: 0, padding: 0, margin: 0 }}>
                <legend className="field__label" style={{ marginBottom: 6 }}>
                  {t('apikeys.scopes')}
                </legend>
                <div className="form-grid">
                  {SCOPES.map((sc) => (
                    <label key={sc} className="row" style={{ gap: 10, alignItems: 'flex-start' }}>
                      <input type="checkbox" checked={scopes.includes(sc)} onChange={() => toggle(sc)} style={{ marginTop: 3 }} />
                      <span>
                        <span className="mono">{sc}</span> · {t(`scope.${sc}`)}
                        <span className="field__hint" style={{ display: 'block' }}>
                          {t(`scope.${sc}.hint`)}
                        </span>
                      </span>
                    </label>
                  ))}
                </div>
              </fieldset>
              {conflict && (
                <label className="callout" data-tone="error" style={{ alignItems: 'flex-start' }}>
                  <input type="checkbox" checked={both} onChange={(e) => setBoth(e.target.checked)} style={{ marginTop: 2 }} />
                  <span>{t('apikeys.conflict')}</span>
                </label>
              )}
              {err && (
                <div className="callout" data-tone="error" role="alert">
                  <AlertTriangle /> {err}
                </div>
              )}
            </div>
            <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
              <button type="button" className="btn btn--ghost" onClick={() => setCreating(false)}>
                {t('action.cancel')}
              </button>
              <button className="btn btn--primary" disabled={busy || (conflict && !both)} aria-busy={busy}>
                {t('apikeys.create')}
              </button>
            </div>
          </form>
        ) : (
          <div className="row" style={{ marginBottom: 'var(--s-4)' }}>
            <button className="btn btn--primary" onClick={() => setCreating(true)}>
              <Plus /> {t('apikeys.new')}
            </button>
          </div>
        )}
        <div className="panel table-wrap">
          {q.error ? (
            <ErrorState error={q.error} onRetry={q.reload} />
          ) : q.data?.length === 0 ? (
            <EmptyState icon={<KeySquare />} title={t('apikeys.emptyTitle')} body={t('apikeys.emptyBody')} />
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>{t('form.name')}</th>
                  <th>{t('apikeys.scopes')}</th>
                  <th>{t('apikeys.lastUsed')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {(q.data ?? []).map((k) => (
                  <tr key={k.id}>
                    <td>
                      {k.name}
                      <div className="faint mono">farranest_{k.prefix}_…</div>
                    </td>
                    <td>
                      <ScopeList scopes={k.scopes} />
                    </td>
                    <td className="num">
                      {k.lastUsedAt ? fmt.rel(k.lastUsedAt) : t('outbound.never')}
                      {k.expiresAt && <div className="faint">{t('apikeys.expiresOn', { d: fmt.day(k.expiresAt) })}</div>}
                    </td>
                    <td style={{ textAlign: 'right' }}>
                      <button className="btn btn--sm btn--ghost" onClick={() => revoke(k)}>
                        <Trash2 /> {t('apikeys.revoke')}
                      </button>
                    </td>
                  </tr>
                ))}
                {!q.data &&
                  [0, 1].map((i) => (
                    <tr key={i}>
                      <td colSpan={4}>
                        <Skeleton />
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          )}
        </div>
      </Section>
      <Section title={t('apikeys.modelTitle')} intro={t('apikeys.modelIntro')}>
        <div className="panel table-wrap">
          <table className="table">
            <tbody>
              {SCOPES.map((sc) => (
                <tr key={sc}>
                  <td className="mono" style={{ width: 120 }}>
                    {sc}
                  </td>
                  <td>{t(`scope.${sc}.hint`)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </Section>
    </>
  )
}
