import {
  Activity,
  ArrowUpCircle,
  DatabaseBackup,
  Download,
  AlertTriangle,
  Bell,
  BookOpen,
  Bot,
  Globe,
  Info,
  FileCode,
  FileUp,
  History,
  KeyRound,
  CloudSun,
  Palette,
  Radar,
  Network,
  NotebookPen,
  RotateCcw,
  Send,
  Server,
  ShieldCheck,
  User as UserIcon,
  Braces,
  KeySquare,
  ChevronRight,
  Copy,
  Trash2,
  Plus,
  UserPlus,
} from 'lucide-react'
import { Fragment, useEffect, useMemo, useState, type FormEvent, type ReactNode } from 'react'
import { encode } from 'uqr'
import { api, ApiError } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import {
  SCOPES,
  proxyKinds,
  type ApiKey,
  type AuditEntry,
  type DiscoveryProvider,
  type NetworkSettings,
  type NotificationSettings,
  type Outbound,
  type ScannerStatus,
  type Scope,
  type NewVersion,
  type SessionInfo,
  type Settings as SettingsT,
  type User,
} from '../api/types'
import { useCopy, useFeedback } from '../components/feedback'
import { EmptyState, DraftInput, ErrorState, Field, Forbidden, PageHeader, Segmented, Skeleton, Switch } from '../components/ui'
import { endOfDay } from '../lib/dates'
import { useI18n, type Key, type Lang, type T } from '../i18n'
import { actorName } from '../lib/actor'
import { subnetOf } from '../lib/cidr'
import { Link } from '../lib/router'
import { applyTheme, getThemePref, type ThemePref } from '../lib/theme'
import { useFeed } from '../lib/useFeed'
import { useSession } from '../session'
import { UpdatesSettingsSection } from './SettingsUpdatePolicy'
import { ApiAndMcp, McpSnippets } from './SettingsApi'
import { SkillsSection } from './Skills'
import { MemorySection } from './Memory'
import { AiSection } from './AiConnections'
import { ConfigFileSection, ManagedBadge } from './ConfigFile'
import { ImportSection } from './SettingsImport'
import { ProxmoxSection } from './SettingsProxmox'
import { StatusPageSection } from './SettingsStatusPage'
import { MessageEditor, ReportPreview, SeveritySelect } from './SettingsNotify'
import { Block, FormSkeleton, Row, SaveFoot, SectionHead, UnitInput, same } from './settingsKit'

type Group = 'personal' | 'monitoring' | 'security' | 'developers'
const GROUPS: Group[] = ['personal', 'monitoring', 'security', 'developers']

const SECTIONS: { id: string; group: Group; icon: typeof Bell; key: Key; admin?: boolean }[] = [
  { id: 'appearance', group: 'personal', icon: Palette, key: 'settings.general' },
  { id: 'account', group: 'personal', icon: UserIcon, key: 'settings.account' },
  { id: 'about', group: 'personal', icon: Info, key: 'settings.about' },
  { id: 'alerts', group: 'monitoring', icon: Bell, key: 'settings.notifications', admin: true },
  { id: 'discovery', group: 'monitoring', icon: Radar, key: 'settings.discovery', admin: true },
  { id: 'scanner', group: 'monitoring', icon: Network, key: 'settings.network', admin: true },
  { id: 'proxmox', group: 'monitoring', icon: Server, key: 'settings.proxmox', admin: true },
  { id: 'status-page', group: 'monitoring', icon: Activity, key: 'settings.statusPage', admin: true },
  { id: 'update-policy', group: 'monitoring', icon: ArrowUpCircle, key: 'settings.updates', admin: true },
  { id: 'ai', group: 'monitoring', icon: Bot, key: 'settings.ai', admin: true },
  { id: 'skills', group: 'monitoring', icon: BookOpen, key: 'settings.skills', admin: true },
  { id: 'memory', group: 'monitoring', icon: NotebookPen, key: 'settings.memory', admin: true },
  { id: 'import', group: 'monitoring', icon: FileUp, key: 'settings.import', admin: true },
  { id: 'config-file', group: 'monitoring', icon: FileCode, key: 'settings.configFile', admin: true },
  // Shared by everyone; whether a person sees it is their Overview choice (section «weather»).
  { id: 'weather', group: 'monitoring', icon: CloudSun, key: 'settings.widgets', admin: true },
  { id: 'users', group: 'security', icon: ShieldCheck, key: 'settings.access', admin: true },
  { id: 'outbound', group: 'security', icon: Globe, key: 'settings.outbound' },
  { id: 'audit', group: 'security', icon: History, key: 'settings.audit' },
  { id: 'backup', group: 'security', icon: DatabaseBackup, key: 'settings.backup', admin: true },
  { id: 'api-keys', group: 'developers', icon: KeySquare, key: 'settings.apikeys', admin: true },
  { id: 'developers', group: 'developers', icon: Braces, key: 'settings.api' },
]

export function Settings({ section = 'appearance' }: { section?: string }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const visible = SECTIONS.filter((s) => isAdmin || !s.admin)
  const cur = SECTIONS.find((s) => s.id === section) ?? SECTIONS[0]
  const body: Record<string, ReactNode> = {
    appearance: <Appearance />,
    account: <Account />,
    about: <About />,
    alerts: <Alerts />,
    discovery: <Discovery />,
    scanner: <Scanner />,
    proxmox: <ProxmoxSection />,
    'status-page': <StatusPageSection />,
    'update-policy': <UpdatesSettingsSection />,
    weather: <WeatherSettings />,
    users: <Access />,
    outbound: <OutboundSection />,
    ai: <AiSection />,
    skills: <SkillsSection />,
    memory: <MemorySection />,
    import: <ImportSection />,
    'config-file': <ConfigFileSection />,
    'api-keys': <ApiKeys />,
    developers: <ApiAndMcp />,
    audit: <Audit />,
    backup: <BackupSection />,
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
                <p id={`settings-group-${g}`} className="settings-nav__label">
                  {t(`settings.group.${g}`)}
                </p>
                <ul className="settings-nav__list" aria-labelledby={`settings-group-${g}`}>
                  {items.map((s) => (
                    <li key={s.id}>
                      <Link to={`/settings/${s.id}`} aria-current={s.id === cur.id ? 'page' : undefined}>
                        <s.icon />
                        {t(s.key)}
                      </Link>
                    </li>
                  ))}
                </ul>
              </div>
            )
          })}
        </nav>
        <div className="set-body">{cur.admin && !isAdmin ? <Forbidden /> : body[cur.id]}</div>
      </div>
    </div>
  )
}

/** The server explains validation problems in plain words (e.g. a proxy header without its IP). */
const errText = (err: unknown, t: T) => (err instanceof ApiError && err.message && err.message !== err.code ? err.message : t('error.generic.title'))

/** Load /settings, edit one section locally, PUT it back. */
function useSettingsSection<K extends keyof SettingsT>(key: K) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<SettingsT>('/settings')
  // Only what is being edited: the rest follows the server, so saving never sends an old copy.
  const [edited, setDraft] = useState<SettingsT[K] | null>(null)
  const [busy, setBusy] = useState(false)
  const draft = edited ?? q.data?.[key] ?? null
  const save = async (e?: FormEvent, value = draft) => {
    e?.preventDefault()
    setBusy(true)
    try {
      const next = await api.put<SettingsT>(`/settings/${key.toLowerCase()}`, key === 'airgap' || key === 'versionCheck' ? { enabled: value } : value)
      setQueryData('/settings', next)
      setDraft(null)
      invalidate('/outbound')
      invalidate('/widgets')
      toast({ text: t('settings.saved'), undo: { action: `settings.${key.toLowerCase()}`, target: `settings:${key.toLowerCase()}` } })
    } catch (err) {
      toast({ text: errText(err, t), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const dirty = !!q.data && draft !== null && !same(draft, q.data[key])
  return { q, draft, setDraft, save, busy, dirty }
}

/* ---------- Personal › Appearance ---------- */

function Appearance() {
  const { t, lang, setLang } = useI18n()
  const [theme, setTheme] = useState<ThemePref>(getThemePref)
  return (
    <>
      <SectionHead title={t('settings.general')} intro={t('set.appearanceIntro')} />
      <div className="panel">
        <Row label={t('settings.theme')} hint={t('set.themeHint')}>
          <Segmented<ThemePref>
            label={t('settings.theme')}
            value={theme}
            onChange={(v) => {
              applyTheme(v)
              setTheme(v)
            }}
            options={[
              { value: 'system', label: t('theme.system') },
              { value: 'light', label: t('theme.light') },
              { value: 'dark', label: t('theme.dark') },
            ]}
          />
        </Row>
        <Row label={t('settings.language')} hint={t('set.languageHint')}>
          <Segmented<Lang>
            label={t('settings.language')}
            value={lang}
            onChange={(v) => {
              setLang(v)
              void api.patch('/account', { language: v }).catch(() => {})
            }}
            options={[
              { value: 'en', label: 'English' },
              { value: 'es', label: 'Español' },
            ]}
          />
        </Row>
      </div>
    </>
  )
}

/* ---------- Personal › Account ---------- */

function Qr({ text }: { text: string }) {
  const { data, size } = encode(text, { border: 2, ecc: 'M' })
  let d = ''
  data.forEach((row, y) => row.forEach((on, x) => on && (d += `M${x},${y}h1v1h-1z`)))
  return (
    // A QR code needs black on white to scan, whatever the theme.
    <svg className="qr" viewBox={`0 0 ${size} ${size}`} width={168} height={168} role="img" aria-label="QR">
      <path d={d} fill="#000" shapeRendering="crispEdges" />
    </svg>
  )
}

/** «Firefox on Linux» from a user agent; the raw string when it is something else (curl, an app). */
function deviceName(ua: string, t: T) {
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : ''
  const os = /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Windows/.test(ua) ? 'Windows' : /Mac OS X/.test(ua) ? 'macOS' : /Linux/.test(ua) ? 'Linux' : ''
  if (browser && os) return t('set.browserOn', { browser, os })
  return browser || os || ua || '—'
}

const SESSIONS_SHOWN = 8

type TotpStart = { secret: string; uri: string }

function Account() {
  const { t, fmt } = useI18n()
  const { user, refresh } = useSession()
  const { toast } = useFeedback()
  const sessions = useQuery<SessionInfo[]>('/account/sessions')
  const [pw, setPw] = useState({ current: '', next: '' })
  const [pwErr, setPwErr] = useState('')
  const [pwBusy, setPwBusy] = useState(false)
  const [totp, setTotp] = useState<TotpStart | null>(null)
  const [code, setCode] = useState('')
  const [codeErr, setCodeErr] = useState('')
  const [offPw, setOffPw] = useState<string | null>(null)
  const [offErr, setOffErr] = useState('')

  const changePw = async (e: FormEvent) => {
    e.preventDefault()
    if (pw.next.length < 10) return setPwErr(t('setup.pwShort'))
    setPwBusy(true)
    try {
      await api.post('/account/password', pw)
      setPw({ current: '', next: '' })
      setPwErr('')
      toast({ text: t('account.pwChanged') })
    } catch (err) {
      setPwErr(err instanceof ApiError && err.code === 'invalid_credentials' ? t('account.pwWrong') : errText(err, t))
    } finally {
      setPwBusy(false)
    }
  }
  const beginTotp = async () => {
    try {
      setTotp(await api.post<TotpStart>('/account/totp/begin'))
    } catch (err) {
      toast({ text: errText(err, t), tone: 'error' })
    }
  }
  const confirmTotp = async (e: FormEvent) => {
    e.preventDefault()
    try {
      await api.post('/account/totp/confirm', { code })
      setTotp(null)
      setCode('')
      setCodeErr('')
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
    try {
      await api.del(`/account/sessions/${s.id}`)
      sessions.reload()
      toast({ text: t('account.sessionClosed') })
    } catch (err) {
      toast({ text: errText(err, t), tone: 'error' })
    }
  }
  const others = (sessions.data ?? []).filter((s) => !s.current)
  const revokeOthers = async () => {
    try {
      await Promise.all(others.map((s) => api.del(`/account/sessions/${s.id}`)))
      toast({ text: t('set.othersClosed', { n: others.length }) })
    } catch (err) {
      toast({ text: errText(err, t), tone: 'error' })
    } finally {
      sessions.reload()
    }
  }
  const [allSessions, setAllSessions] = useState(false)
  const shown = allSessions ? sessions.data ?? [] : (sessions.data ?? []).slice(0, SESSIONS_SHOWN)

  return (
    <>
      <SectionHead title={t('settings.account')} intro={t('set.accountIntro', { name: user.username })} />

      <form className="panel set-block" onSubmit={changePw}>
        <div className="set-block__head">
          <div className="set-block__title">
            <h3>{t('account.password')}</h3>
            <p>{t('set.passwordHint')}</p>
          </div>
        </div>
        <div className="set-block__body form-grid">
          <input type="text" autoComplete="username" value={user.username} readOnly hidden />
          <Field label={t('account.current')}>
            {(id) => <input id={id} type="password" autoComplete="current-password" className="input" value={pw.current} onChange={(e) => setPw({ ...pw, current: e.target.value })} />}
          </Field>
          <Field label={t('account.new')} hint={t('setup.pwHint')} error={pwErr}>
            {(id, d) => <input id={id} aria-describedby={d} aria-invalid={!!pwErr || undefined} type="password" autoComplete="new-password" className="input" value={pw.next} onChange={(e) => setPw({ ...pw, next: e.target.value })} />}
          </Field>
        </div>
        <SaveFoot dirty={!!pw.current && !!pw.next} busy={pwBusy} label={t('set.changePassword')} note={<span />} />
      </form>

      <Block
        title={t('account.totp')}
        hint={t('account.totpIntro')}
        control={
          !totp && (
            <span className="row" style={{ gap: 'var(--s-3)' }}>
              {user.totp ? (
                <span className="badge" data-status="up">
                  {t('account.totpActive')}
                </span>
              ) : (
                <span className="badge">{t('account.totpInactive')}</span>
              )}
              {offPw === null &&
                (user.totp ? (
                  <button type="button" className="btn btn--sm" onClick={() => setOffPw('')}>
                    {t('account.totpOff')}
                  </button>
                ) : (
                  <button type="button" className="btn btn--sm" onClick={beginTotp}>
                    <KeyRound /> {t('account.totpSetup')}
                  </button>
                ))}
            </span>
          )
        }
      >
        {user.totp && offPw !== null && !totp && (
          <form className="set-block__body set-inline-form" onSubmit={disableTotp}>
            <Field label={t('account.current')} hint={t('account.totpOffBody')} error={offErr}>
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
        {totp && (
          <form className="set-block__body set-totp" onSubmit={confirmTotp}>
            <Qr text={totp.uri} />
            <div className="stack" style={{ flex: 1, minWidth: 220, gap: 'var(--s-3)' }}>
              <p className="muted">{t('account.totpScan')}</p>
              <code className="set-secret">{totp.secret.replace(/(.{4})/g, '$1 ').trim()}</code>
              <Field label={t('account.totpCode')} error={codeErr}>
                {(id, d) => <input id={id} aria-describedby={d} className="input num" style={{ maxWidth: 160 }} inputMode="numeric" autoComplete="one-time-code" maxLength={6} value={code} onChange={(e) => setCode(e.target.value.replace(/\D/g, ''))} />}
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
      </Block>

      <Block
        title={t('account.sessions')}
        hint={t('account.sessionsIntro')}
        control={
          others.length > 0 && (
            <button type="button" className="btn btn--sm" onClick={revokeOthers}>
              {t('set.signOutOthers', { n: others.length })}
            </button>
          )
        }
        foot={
          !allSessions &&
          (sessions.data?.length ?? 0) > SESSIONS_SHOWN && (
            <button type="button" className="btn btn--sm btn--ghost" onClick={() => setAllSessions(true)}>
              {t('set.showAll', { n: sessions.data!.length })}
            </button>
          )
        }
      >
        {sessions.error ? (
          <ErrorState error={sessions.error} onRetry={sessions.reload} />
        ) : (
          <div className="table-wrap set-table">
            <table className="table">
              <thead>
                <tr>
                  <th>{t('account.device')}</th>
                  <th>{t('set.ip')}</th>
                  <th data-align="end">{t('account.lastSeen')}</th>
                  <th aria-label={t('set.actions')} />
                </tr>
              </thead>
              <tbody>
                {shown.map((s) => (
                  <tr key={s.id}>
                    <td title={s.userAgent}>
                      {deviceName(s.userAgent, t)}
                      {s.current && <span className="badge badge--accent set-tag">{t('account.thisDevice')}</span>}
                    </td>
                    <td className="mono">{s.ip}</td>
                    <td className="num" data-align="end">
                      {s.current ? t('set.now') : fmt.rel(s.lastSeen)}
                    </td>
                    <td data-align="end">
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
          </div>
        )}
      </Block>
    </>
  )
}

/* ---------- Monitoring › Alerts ---------- */

const timeZones: string[] = (() => {
  try {
    return (Intl as unknown as { supportedValuesOf: (k: string) => string[] }).supportedValuesOf('timeZone')
  } catch {
    return []
  }
})()

function Alerts() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<NotificationSettings>('/settings/notifications')
  const gen = useSettingsSection('general')
  const [edited, setD] = useState<NotificationSettings | null>(null)
  const d = edited ?? q.data
  const [busy, setBusy] = useState(false)
  const [openMsg, setOpenMsg] = useState<Set<string>>(new Set())
  const [showReport, setShowReport] = useState(false)
  const err = q.error ?? gen.q.error
  if (err) return <ErrorState error={err} onRetry={() => (q.reload(), gen.q.reload())} />
  if (!d || !gen.draft) {
    return (
      <>
        <SectionHead title={t('settings.notifications')} intro={t('set.alertsIntro')} />
        <FormSkeleton rows={4} />
      </>
    )
  }
  const g = gen.draft
  const notifDirty = !!q.data && !same(d, q.data)
  const dirty = notifDirty || gen.dirty

  // One form, two endpoints: the server part lives in /settings/general.
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    try {
      if (gen.dirty) {
        const next = await api.put<SettingsT>('/settings/general', g)
        setQueryData('/settings', next)
        gen.setDraft(null)
      }
      if (notifDirty) {
        const next = await api.put<NotificationSettings>('/settings/notifications', d)
        setQueryData('/settings/notifications', next)
        setD(null)
        invalidate('/outbound')
      }
      invalidate('/settings/notifications/report')
      // Undo reverts one audit entry; offer it only when one part changed.
      const undo = gen.dirty !== notifDirty ? (notifDirty ? { action: 'settings.notifications', target: 'settings:notifications' } : { action: 'settings.general', target: 'settings:general' }) : undefined
      toast({ text: t('settings.saved'), undo })
    } catch (er) {
      // E.g. a new ntfy server without retyping its token.
      toast({ text: errText(er, t), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const test = async (channel: string) => {
    try {
      await api.post('/settings/notifications/test', { channel })
      toast({ text: t('notif.testSent') })
    } catch (er) {
      toast({ text: t('notif.testFailed', { why: er instanceof ApiError ? er.message : '' }), tone: 'error' })
    }
  }
  // A test uses what the server holds, so unsaved edits would test the old values.
  const testBtn = (channel: string, savedOn: boolean) => (
    <button type="button" className="btn btn--sm" disabled={notifDirty || !savedOn} title={notifDirty || !savedOn ? t('notif.shoutrrrSaveFirst') : undefined} onClick={() => test(channel)}>
      <Send /> {t('notif.test')}
    </button>
  )
  const managed = d.managed
  const setNtfy = (p: Partial<NotificationSettings['ntfy']>) => setD({ ...d, ntfy: { ...d.ntfy, ...p } })
  const setHook = (p: Partial<NotificationSettings['webhook']>) => setD({ ...d, webhook: { ...d.webhook, ...p } })
  const setBeat = (p: Partial<NotificationSettings['heartbeat']>) => setD({ ...d, heartbeat: { ...d.heartbeat, ...p } })

  return (
    <form onSubmit={save} noValidate>
      <SectionHead title={t('settings.notifications')} intro={t('set.alertsIntro')} />

      <Block title={t('set.server')} hint={t('set.serverHint')}>
        <div className="set-block__body form-grid">
          <Field label={t('settings.publicUrl')} hint={t('set.publicUrlHint')}>
            {(id, h) => <input id={id} aria-describedby={h} className="input mono" placeholder="https://farranest.home.arpa" value={g.publicUrl} onChange={(e) => gen.setDraft({ ...g, publicUrl: e.target.value })} />}
          </Field>
          <Field label={t('settings.timezone')} hint={t('set.timezoneHint')}>
            {(id, h) => (
              <>
                <input id={id} aria-describedby={h} className="input" list={`${id}-tz`} placeholder="Etc/UTC" value={g.timezone} onChange={(e) => gen.setDraft({ ...g, timezone: e.target.value })} />
                <datalist id={`${id}-tz`}>
                  {timeZones.map((z) => (
                    <option key={z} value={z} />
                  ))}
                </datalist>
              </>
            )}
          </Field>
          <Field label={t('settings.serverLanguage')} hint={t('settings.serverLanguageHint')}>
            {(id, h) => (
              <select id={id} aria-describedby={h} className="select" value={g.language === 'es' ? 'es' : 'en'} onChange={(e) => gen.setDraft({ ...g, language: e.target.value as Lang })}>
                <option value="en">English</option>
                <option value="es">Español</option>
              </select>
            )}
          </Field>
          <Field label={t('settings.selfCheck')} hint={t('set.selfCheckHint')} className="span-2">
            {(id, h) => <input id={id} aria-describedby={h} className="input mono" placeholder="192.0.2.1:53" value={g.selfCheckTarget ?? ''} onChange={(e) => gen.setDraft({ ...g, selfCheckTarget: e.target.value })} />}
          </Field>
        </div>
      </Block>

      <Block
        title="ntfy"
        hint={t('set.ntfyHint')}
        control={
          <span className="row" style={{ gap: 'var(--s-3)' }}>
            {managed?.ntfy && <ManagedBadge />}
            <Switch checked={d.ntfy.enabled} disabled={managed?.ntfy} onChange={(v) => setNtfy({ enabled: v })} label={t('notif.ntfyEnable')} />
          </span>
        }
        foot={
          d.ntfy.enabled && (
            <div className="row">
              <span className="set-note">{t('notif.priorities')}</span>
              {testBtn('ntfy', !!q.data?.ntfy.enabled)}
            </div>
          )
        }
      >
        {d.ntfy.enabled && (
          <fieldset className="set-fieldset" disabled={managed?.ntfy}>
          <div className="set-block__body form-grid">
            <Field label={t('notif.server')} hint={t('notif.serverHint')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input mono" value={d.ntfy.server} onChange={(e) => setNtfy({ server: e.target.value })} />}
            </Field>
            <Field label={t('notif.topic')} hint={t('notif.topicHint')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input mono" value={d.ntfy.topic} onChange={(e) => setNtfy({ topic: e.target.value })} />}
            </Field>
            <Field label={t('notif.token')} hint={d.ntfy.hasToken ? t('notif.tokenSaved') : t('notif.tokenHint')}>
              {(id, h) => <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={d.ntfy.hasToken ? '••••••••' : 'tk_…'} value={d.ntfy.token ?? ''} onChange={(e) => setNtfy({ token: e.target.value })} />}
            </Field>
            <Field label={t('notif.click')} hint={t('set.clickHint')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input mono" placeholder={g.publicUrl || 'https://farranest.home.arpa'} value={d.ntfy.clickBaseUrl} onChange={(e) => setNtfy({ clickBaseUrl: e.target.value })} />}
            </Field>
            <Field label={t('notif.minSeverity')} hint={t('notif.minSeverityHint')}>
              {(id, h) => <SeveritySelect id={id} describedBy={h} value={d.ntfy.minSeverity} onChange={(v) => setNtfy({ minSeverity: v })} />}
            </Field>
            <details className="form-group span-2" open={!!(d.ntfy.titleTemplate || d.ntfy.bodyTemplate) || undefined}>
              <summary>{t('notif.message')}</summary>
              <MessageEditor channel="ntfy" route={d.ntfy} onChange={setNtfy} />
            </details>
          </div>
          </fieldset>
        )}
      </Block>

      <Block
        title={t('notif.webhook')}
        hint={t('set.webhookHint')}
        control={<Switch checked={d.webhook.enabled} onChange={(v) => setHook({ enabled: v })} label={t('notif.webhookEnable')} />}
        foot={
          d.webhook.enabled && (
            <div className="row">
              <a className="set-note" href="https://farravid.github.io/farranest/notifications/#webhook-for-agents" target="_blank" rel="noopener">
                {t('set.webhookDocs')}
              </a>
              {testBtn('webhook', !!q.data?.webhook.enabled)}
            </div>
          )
        }
      >
        {d.webhook.enabled && (
          <>
            <div className="set-block__body form-grid">
              <Field label={t('set.webhookUrl')}>
                {(id) => <input id={id} className="input mono" value={d.webhook.url} onChange={(e) => setHook({ url: e.target.value })} placeholder="https://n8n.home.arpa/webhook/farranest" />}
              </Field>
              <Field label={t('notif.secret')} hint={d.webhook.hasSecret ? t('notif.tokenSaved') : t('notif.secretHint')}>
                {(id, h) => <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={d.webhook.hasSecret ? '••••••••' : undefined} value={d.webhook.secret ?? ''} onChange={(e) => setHook({ secret: e.target.value })} />}
              </Field>
              <Field label={t('notif.minSeverity')} hint={t('notif.webhookSeverityHint')}>
                {(id, h) => <SeveritySelect id={id} describedBy={h} value={d.webhook.minSeverity} onChange={(v) => setHook({ minSeverity: v })} />}
              </Field>
            </div>
            <Row label={t('notif.includeLogs')} hint={t('notif.includeLogsHint')}>
              {(d.webhook.includeLogs ?? true) && (
                <UnitInput unit={t('set.unitLines')} min={0} max={200} aria-label={t('notif.logLines')} value={d.webhook.logLines ?? 30} onChange={(e) => setHook({ logLines: Number(e.target.value) })} />
              )}
              <Switch checked={d.webhook.includeLogs ?? true} onChange={(v) => setHook({ includeLogs: v })} label={t('notif.includeLogs')} />
            </Row>
          </>
        )}
      </Block>

      <Block
        title={t('set.otherChannels')}
        hint={t('set.shoutrrrHint')}
        control={
          <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, shoutrrr: [...d.shoutrrr, { id: '', name: '', enabled: true }] })}>
            <Plus /> {t('notif.shoutrrrAdd')}
          </button>
        }
      >
        {d.shoutrrr.length > 0 && (
          <div className="table-wrap set-table">
            <table className="table">
              <thead>
                <tr>
                  <th style={{ width: '28%' }}>{t('notif.shoutrrrName')}</th>
                  <th>{t('notif.shoutrrrUrl')}</th>
                  <th style={{ width: 72 }}>{t('set.on')}</th>
                  <th style={{ width: 200 }} aria-label={t('set.actions')} />
                </tr>
              </thead>
              <tbody>
                {d.shoutrrr.map((c, i) => {
                  const set = (patch: Partial<typeof c>) => setD({ ...d, shoutrrr: d.shoutrrr.map((x, j) => (j === i ? { ...x, ...patch } : x)) })
                  const key = c.id || `new-${i}`
                  const editing = openMsg.has(key)
                  const fixed = !!managed?.channels?.includes(c.id)
                  return (
                    <Fragment key={key}>
                      <tr>
                        <td>
                          <input className="input" aria-label={t('notif.shoutrrrName')} placeholder="Telegram" value={c.name} disabled={fixed} onChange={(e) => set({ name: e.target.value })} />
                        </td>
                        <td>
                          <input
                            type="password"
                            autoComplete="off"
                            className="input mono"
                            aria-label={t('notif.shoutrrrUrl')}
                            title={c.id ? t('notif.shoutrrrUrlSaved', { scheme: c.scheme ?? '' }) : t('notif.shoutrrrUrlHint')}
                            placeholder={c.id ? t('set.savedScheme', { scheme: c.scheme ?? '' }) : 'telegram://token@telegram?chats=…'}
                            value={c.url ?? ''}
                            disabled={fixed}
                            onChange={(e) => set({ url: e.target.value })}
                          />
                        </td>
                        <td>
                          <Switch checked={c.enabled} disabled={fixed} onChange={(v) => set({ enabled: v })} label={t('notif.shoutrrrEnable')} />
                        </td>
                        <td data-align="end">
                          <span className="row" style={{ gap: 'var(--s-1)', justifyContent: 'flex-end' }}>
                            <button type="button" className="btn btn--sm" aria-expanded={editing} onClick={() => setOpenMsg((o) => (o.has(key) ? new Set([...o].filter((x) => x !== key)) : new Set([...o, key])))}>
                              {t('notif.options')}
                            </button>
                            <button type="button" className="btn btn--sm" disabled={!c.id || notifDirty} title={!c.id || notifDirty ? t('notif.shoutrrrSaveFirst') : undefined} onClick={() => test(`shoutrrr:${c.id}`)}>
                              <Send /> {t('notif.test')}
                            </button>
                            {fixed ? (
                              <ManagedBadge />
                            ) : (
                              <button type="button" className="icon-btn" aria-label={t('set.removeChannel', { name: c.name || t('set.unnamed') })} onClick={() => setD({ ...d, shoutrrr: d.shoutrrr.filter((_, j) => j !== i) })}>
                                <Trash2 />
                              </button>
                            )}
                          </span>
                        </td>
                      </tr>
                      {editing && (
                        <tr className="msg-row">
                          <td colSpan={4}>
                            <fieldset className="set-fieldset" disabled={fixed}>
                            <Field label={t('notif.minSeverity')} hint={t('notif.minSeverityHint')} className="msg-row__severity">
                              {(id, h) => <SeveritySelect id={id} describedBy={h} value={c.minSeverity} onChange={(v) => set({ minSeverity: v })} />}
                            </Field>
                            <MessageEditor channel="shoutrrr" route={c} onChange={set} />
                            </fieldset>
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Block>

      <Block
        title={t('notif.quiet')}
        hint={t('notif.quietHint', { tz: g.timezone || 'Etc/UTC' })}
        control={
          <span className="row" style={{ gap: 'var(--s-3)' }}>
            {managed?.quietHours && <ManagedBadge />}
            <Switch checked={d.quietHours.enabled} disabled={managed?.quietHours} onChange={(v) => setD({ ...d, quietHours: { ...d.quietHours, enabled: v } })} label={t('notif.quietEnable')} />
          </span>
        }
      >
        {d.quietHours.enabled && (
          <fieldset className="set-fieldset" disabled={managed?.quietHours}>
          <div className="set-block__body form-grid">
            <Field label={t('notif.quietFrom')}>
              {(id) => <input id={id} type="time" className="input num" value={d.quietHours.from} onChange={(e) => setD({ ...d, quietHours: { ...d.quietHours, from: e.target.value } })} />}
            </Field>
            <Field label={t('notif.quietTo')}>
              {(id) => <input id={id} type="time" className="input num" value={d.quietHours.to} onChange={(e) => setD({ ...d, quietHours: { ...d.quietHours, to: e.target.value } })} />}
            </Field>
          </div>
          </fieldset>
        )}
      </Block>

      <Block title={t('notif.maintenance')} hint={t('notif.maintenanceHint')} control={<Switch checked={d.maintenanceNotices} onChange={(v) => setD({ ...d, maintenanceNotices: v })} label={t('notif.maintenance')} />} />

      <Block
        title={t('notif.report')}
        hint={t('notif.reportHint', { tz: g.timezone || 'Etc/UTC' })}
        control={<Switch checked={d.monthlyReport} onChange={(v) => setD({ ...d, monthlyReport: v })} label={t('notif.reportEnable')} />}
        foot={
          <button type="button" className="btn btn--sm" aria-expanded={showReport} onClick={() => setShowReport(!showReport)}>
            {t(showReport ? 'notif.reportHide' : 'notif.reportShow')}
          </button>
        }
      >
        {showReport && <ReportPreview />}
      </Block>

      <Block title={t('notif.heartbeat')} hint={t('notif.heartbeatIntro')} control={<Switch checked={d.heartbeat.enabled} onChange={(v) => setBeat({ enabled: v })} label={t('notif.heartbeatEnable')} />}>
        {d.heartbeat.enabled && (
          <div className="set-block__body form-grid">
            <Field label={t('notif.heartbeatUrl')}>
              {(id) => <input id={id} className="input mono" placeholder="https://hc-ping.com/…" value={d.heartbeat.url} onChange={(e) => setBeat({ url: e.target.value })} />}
            </Field>
            <Field label={t('set.every')}>
              {(id) => <UnitInput id={id} unit={t('set.unitSeconds')} min={30} value={d.heartbeat.interval} onChange={(e) => setBeat({ interval: Number(e.target.value) })} />}
            </Field>
          </div>
        )}
      </Block>

      <SaveFoot dirty={dirty} busy={busy} />
    </form>
  )
}

/* ---------- Monitoring › Discovery ---------- */

function Discovery() {
  const { t, fmt } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<DiscoveryProvider[]>('/discovery/providers')
  const [scanning, setScanning] = useState(false)
  const update = async (p: DiscoveryProvider, patch: ProviderPatch) => {
    try {
      await api.put(`/discovery/providers/${p.kind}`, { enabled: p.enabled, endpoint: p.endpoint, ...patch })
      q.reload()
      toast({ text: t('settings.saved') })
    } catch (err) {
      toast({ text: errText(err, t), tone: 'error' })
    }
  }
  const scan = async () => {
    setScanning(true)
    try {
      await api.post('/discovery/scan')
      invalidate('/discovered')
      q.reload()
      toast({ text: t('discovery.scanStarted') })
    } catch (err) {
      toast({ text: errText(err, t), tone: 'error' })
    } finally {
      setScanning(false)
    }
  }
  const isProxy = (p: DiscoveryProvider) => (proxyKinds as string[]).includes(p.kind)
  const table = (pick: (p: DiscoveryProvider) => boolean) =>
    q.error ? (
      <ErrorState error={q.error} onRetry={q.reload} />
    ) : (
      <div className="table-wrap set-table">
        <table className="table">
          <thead>
            <tr>
              <th style={{ width: '34%' }}>{t('set.source')}</th>
              <th>{t('set.address')}</th>
              <th style={{ width: 72 }}>{t('set.on')}</th>
            </tr>
          </thead>
          <tbody>
            {q.data
              ? q.data.filter(pick).map((p) => <ProviderRow key={p.kind} p={p} onSave={(patch) => update(p, patch)} fmtRel={fmt.rel} />)
              : [0, 1].map((i) => (
                  <tr key={i}>
                    <td colSpan={3}>
                      <Skeleton />
                    </td>
                  </tr>
                ))}
          </tbody>
        </table>
      </div>
    )
  return (
    <>
      <SectionHead
        title={t('settings.discovery')}
        intro={`${t('set.discoveryIntro')} ${t('set.autosave')}.`}
        actions={
          <button className="btn btn--sm" onClick={scan} disabled={scanning} aria-busy={scanning}>
            <Radar /> {t('discovery.scanNow')}
          </button>
        }
      />
      <Block title={t('set.containersAndUnits')}>
        {table((p) => !isProxy(p))}
      </Block>
      <Block title={t('discovery.proxies')} hint={t('discovery.proxiesIntro')}>
        {table(isProxy)}
      </Block>
      <Block title={t('discovery.labels')} hint={t('discovery.labelsIntro')}>
        <div className="set-block__body">
          <pre className="code-block">{`services:
  jellyfin:
    image: jellyfin/jellyfin
    labels:
      farranest.name: "Jellyfin"
      farranest.group: "Multimedia"
      farranest.icon: "jellyfin"
      farranest.url: "https://jellyfin.home.arpa"
      # farranest.enable: "false"  → ${t('discovery.labelsIgnore')}`}</pre>
        </div>
      </Block>
    </>
  )
}

type ProviderPatch = Partial<Pick<DiscoveryProvider, 'enabled' | 'endpoint' | 'user'>> & { secret?: string }

// Label adapters read Docker, so they have no address of their own.
const fromLabels = (kind: string) => kind === 'caddy-labels' || kind === 'traefik-labels'

const PROVIDER_STATUS = { ok: 'up', error: 'down', off: 'unknown' } as const

function ProviderRow({ p, onSave, fmtRel }: { p: DiscoveryProvider; onSave: (patch: ProviderPatch) => void; fmtRel: (s: string | null) => string }) {
  const { t } = useI18n()
  const [typedEndpoint, setEndpoint] = useState<string | null>(null)
  const [typedUser, setUser] = useState<string | null>(null)
  const endpoint = typedEndpoint ?? p.endpoint
  const user = typedUser ?? p.user ?? ''
  // Once saved, the field follows the server again; what was typed meanwhile stays.
  useEffect(() => setEndpoint((v) => (v === p.endpoint ? null : v)), [p.endpoint])
  useEffect(() => setUser((v) => (v === p.user ? null : v)), [p.user])
  const [cred, setCred] = useState('')
  const fixed: Record<string, string> = { docker: 'Docker', systemd: 'systemd', caddyfile: 'Caddyfile', npm: 'Nginx Proxy Manager' }
  const name = fixed[p.kind] ?? t(`discovery.kind.${p.kind}` as Key)
  const state = p.status === 'off' ? t('discovery.off') : p.status === 'error' ? p.error ?? t('discovery.error') : t('discovery.ok', { n: p.found, when: fmtRel(p.lastRun) })
  return (
    <tr>
      <td>
        <span className="set-source">
          <span className="dot" data-status={PROVIDER_STATUS[p.status]} aria-hidden="true" />
          <span className="set-source__name">{name}</span>
          <span className="set-source__state" data-tone={p.status === 'error' ? 'down' : undefined} title={state}>
            {state}
          </span>
        </span>
      </td>
      <td>
        {fromLabels(p.kind) ? (
          <span className="faint">{t('discovery.fromLabels')}</span>
        ) : (
          <span className="set-provider-fields">
            <input
              className="input mono"
              value={endpoint}
              placeholder={p.kind === 'traefik-api' ? 'http://traefik:8080' : p.kind === 'npm' ? 'http://npm:81' : p.kind === 'docker' ? 'tcp://socket-proxy:2375' : undefined}
              aria-label={t('discovery.endpoint', { name })}
              onChange={(e) => setEndpoint(e.target.value)}
              onBlur={() => endpoint !== p.endpoint && onSave({ endpoint })}
            />
            {p.kind === 'npm' && (
              <>
                <input className="input" value={user} autoComplete="off" aria-label={t('discovery.user', { name })} placeholder="admin@example.com" onChange={(e) => setUser(e.target.value)} onBlur={() => user !== (p.user ?? '') && onSave({ endpoint, user })} />
                <input
                  className="input"
                  type="password"
                  value={cred}
                  autoComplete="new-password"
                  aria-label={t('discovery.secret', { name })}
                  placeholder={p.hasSecret ? t('discovery.secretKept') : t('login.password')}
                  onChange={(e) => setCred(e.target.value)}
                  onBlur={() => {
                    if (cred) {
                      onSave({ endpoint, secret: cred })
                      setCred('')
                    }
                  }}
                />
              </>
            )}
          </span>
        )}
      </td>
      <td>
        <Switch checked={p.enabled} onChange={(v) => onSave({ enabled: v, endpoint })} label={t('discovery.enable', { name })} />
      </td>
    </tr>
  )
}

/* ---------- Monitoring › Network scanner ---------- */

function Scanner() {
  const { t, fmt } = useI18n()
  const { toast } = useFeedback()
  const q = useQuery<NetworkSettings>('/settings/network')
  const scanner = useQuery<ScannerStatus>('/network/scanner')
  const [edited, setD] = useState<(NetworkSettings & { subnetsText: string }) | null>(null)
  const d = edited ?? (q.data && { ...q.data, subnetsText: q.data.subnets.join('\n') })
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<{ subnets?: string; interval?: string; away?: string }>({})
  const head = <SectionHead title={t('settings.network')} intro={t('netset.intro')} />
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!d)
    return (
      <>
        {head}
        <FormSkeleton rows={3} />
      </>
    )

  const subnets = d.subnetsText
    .split(/[\n,]+/)
    .map((x) => x.trim())
    .filter(Boolean)
  const body: NetworkSettings = { subnets, interval: d.interval, dnsServer: d.dnsServer, alertUnknown: d.alertUnknown, alertRandom: d.alertRandom, awayMinutes: d.awayMinutes }
  const dirty = !!q.data && !same(body, { subnets: q.data.subnets, interval: q.data.interval, dnsServer: q.data.dnsServer, alertUnknown: q.data.alertUnknown, alertRandom: q.data.alertRandom, awayMinutes: q.data.awayMinutes })

  const save = async (e: FormEvent) => {
    e.preventDefault()
    const bad = subnets.find((s) => !/^\d{1,3}(\.\d{1,3}){3}\/\d{1,2}$/.test(s))
    const next = {
      subnets: bad ? t('netset.badSubnet', { s: bad }) : undefined,
      interval: d.interval < 60 || d.interval > 3600 ? t('netset.badInterval') : undefined,
      away: d.awayMinutes < 5 || d.awayMinutes > 1440 ? t('netset.badAway') : undefined,
    }
    setErr(next)
    if (next.subnets || next.interval || next.away) return
    setBusy(true)
    try {
      const saved = await api.put<NetworkSettings>('/settings/network', body)
      setQueryData('/settings/network', saved)
      setD(null)
      invalidate('/network/scanner')
      toast({ text: t('settings.saved'), undo: { action: 'settings.network', target: 'settings:network' } })
    } catch (er) {
      toast({ text: errText(er, t), tone: 'error' })
    } finally {
      setBusy(false)
    }
  }
  const s = scanner.data
  const detected = s?.interfaces ?? []
  return (
    <form onSubmit={save} noValidate>
      {head}
      <div className="set-status" role="status">
        <span className="dot" data-status={!s ? 'unknown' : s.connected ? 'up' : 'down'} aria-hidden="true" />
        {!s ? (
          <Skeleton w={240} />
        ) : s.connected ? (
          <span>
            {t('set.scannerOn', { v: s.version })}
            {s.lastScan && <span className="faint"> · {t('set.scannerLast', { when: fmt.rel(s.lastScan.endedAt), n: s.lastScan.devices })}</span>}
          </span>
        ) : (
          <span>{t('set.scannerOff')}</span>
        )}
      </div>
      <Block>
        <div className="set-block__body form-grid">
          <Field
            label={t('netset.subnets')}
            className="span-2"
            error={err.subnets}
            hint={detected.length ? t('netset.subnetsAuto', { list: detected.map((i) => `${i.cidr} (${i.name})`).join(', ') }) : t('netset.subnetsHint')}
          >
            {(fid, h) => (
              <textarea id={fid} aria-describedby={h} aria-invalid={!!err.subnets || undefined} className="textarea mono" rows={3} placeholder={detected.map((i) => subnetOf(i.cidr)).join('\n') || '192.0.2.0/24'} value={d.subnetsText} onChange={(e) => setD({ ...d, subnetsText: e.target.value })} />
            )}
          </Field>
          <Field label={t('set.scanEvery')} hint={t('set.scanEveryHint')} error={err.interval}>
            {(fid, h) => <UnitInput id={fid} aria-describedby={h} aria-invalid={!!err.interval || undefined} unit={t('set.unitSeconds')} min={60} max={3600} value={d.interval} onChange={(e) => setD({ ...d, interval: Number(e.target.value) })} />}
          </Field>
          <Field label={t('netset.dns')} hint={t('netset.dnsHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" placeholder="192.0.2.1" value={d.dnsServer} onChange={(e) => setD({ ...d, dnsServer: e.target.value })} />}
          </Field>
        </div>
      </Block>
      <Block title={t('set.newDevices')}>
        <Row label={t('netset.alertUnknown')} hint={t('netset.alertUnknownHint')}>
          <Switch checked={d.alertUnknown} onChange={(v) => setD({ ...d, alertUnknown: v })} label={t('netset.alertUnknown')} />
        </Row>
        <Row label={t('netset.alertRandom')} hint={t('netset.alertRandomHint')}>
          <Switch checked={d.alertRandom} disabled={!d.alertUnknown} onChange={(v) => setD({ ...d, alertRandom: v })} label={t('netset.alertRandom')} />
        </Row>
      </Block>
      <Block title={t('netset.presence')}>
        <div className="set-block__body form-grid">
          <Field label={t('netset.away')} hint={t('netset.awayHint')} error={err.away}>
            {(fid, h) => <UnitInput id={fid} aria-describedby={h} aria-invalid={!!err.away || undefined} unit={t('set.unitMinutes')} min={5} max={1440} value={d.awayMinutes} onChange={(e) => setD({ ...d, awayMinutes: Number(e.target.value) })} />}
          </Field>
        </div>
      </Block>
      <SaveFoot dirty={dirty} busy={busy} />
    </form>
  )
}

/* ---------- Monitoring › Weather ---------- */

function WeatherSettings() {
  const { t } = useI18n()
  const s = useSettingsSection('weather')
  const head = <SectionHead title={t('widget.weather')} intro={t('widgets.weatherIntro')} />
  if (s.q.error) return <ErrorState error={s.q.error} onRetry={s.q.reload} />
  if (!s.draft)
    return (
      <>
        {head}
        <FormSkeleton />
      </>
    )
  const w = s.draft
  return (
    <form onSubmit={s.save}>
      {head}
      <Block title={t('widgets.weatherEnable')} hint={t('widgets.weatherHint')} control={<Switch checked={w.enabled} onChange={(v) => s.setDraft({ ...w, enabled: v })} label={t('widgets.weatherEnable')} />}>
        <div className="set-block__body form-grid">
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
            {(id) => <DraftInput id={id} type="number" step="0.01" className="input num" value={w.latitude} onText={(v) => s.setDraft({ ...w, latitude: Number(v) })} />}
          </Field>
          <Field label={t('widgets.lon')}>
            {(id) => <DraftInput id={id} type="number" step="0.01" className="input num" value={w.longitude} onText={(v) => s.setDraft({ ...w, longitude: Number(v) })} />}
          </Field>
        </div>
      </Block>
      <SaveFoot dirty={s.dirty} busy={s.busy} />
    </form>
  )
}

/* ---------- Security › Backup and restore ---------- */

interface SelfBackupStatus {
  dir: string
  last: { at: string; file?: string; bytes?: number; error?: string } | null
}

const RESTORE_STEPS = `docker compose stop farranest
docker compose run --rm --no-deps -v /path/to/farranest-copy.db:/restore.db:ro \\
  farranest restore /restore.db
docker compose start farranest`

function BackupSection() {
  const { t, fmt } = useI18n()
  const copy = useCopy()
  const s = useSettingsSection('selfBackup')
  const st = useQuery<SelfBackupStatus>('/system/backup/status')
  const head = <SectionHead title={t('settings.backup')} intro={t('backup.intro')} />
  if (s.q.error) return <ErrorState error={s.q.error} onRetry={s.q.reload} />
  if (!s.draft)
    return (
      <>
        {head}
        <FormSkeleton />
      </>
    )
  const d = s.draft
  const last = st.data?.last
  return (
    <>
      {head}
      <Block title={t('backup.download')} hint={t('backup.downloadHint')}>
        <div className="set-block__body stack" style={{ gap: 'var(--s-3)' }}>
          <div className="callout" data-tone="warn">
            <AlertTriangle aria-hidden="true" /> {t('backup.keyWarning')}
          </div>
          <a className="btn" style={{ alignSelf: 'flex-start' }} href="api/v1/system/backup" download>
            <Download /> {t('backup.downloadAction')}
          </a>
        </div>
      </Block>
      <Block title={t('backup.restore')} hint={t('backup.restoreHint')}>
        <div className="set-block__body stack" style={{ gap: 'var(--s-2)' }}>
          <pre className="code-block">{RESTORE_STEPS}</pre>
          <button type="button" className="btn btn--sm" style={{ alignSelf: 'flex-start' }} onClick={() => copy(RESTORE_STEPS)}>
            <Copy /> {t('action.copy')}
          </button>
          <p className="set-note">{t('backup.restoreChecks')}</p>
          <div className="callout" data-tone="warn">
            <AlertTriangle aria-hidden="true" /> {t('backup.restoreAfter')}
          </div>
        </div>
      </Block>
      <form onSubmit={s.save} noValidate>
        <Block title={t('backup.auto')} hint={t('backup.autoHint')} control={<Switch checked={d.enabled} onChange={(v) => s.setDraft({ ...d, enabled: v })} label={t('backup.auto')} />}>
          {d.enabled && (
            <div className="set-block__body form-grid">
              <Field label={t('backup.dir')} hint={t('backup.dirHint')}>
                {(id) => <input id={id} className="input mono" value={d.dir} placeholder={st.data?.dir} onChange={(e) => s.setDraft({ ...d, dir: e.target.value })} />}
              </Field>
              <Field label={t('backup.every')}>
                {(id) => <UnitInput id={id} unit="h" min={1} max={720} value={d.everyHours} onChange={(e) => s.setDraft({ ...d, everyHours: Number(e.target.value) })} />}
              </Field>
              <Field label={t('backup.keep')}>
                {(id) => <input id={id} type="number" className="input num" min={1} max={365} value={d.keep} onChange={(e) => s.setDraft({ ...d, keep: Number(e.target.value) })} />}
              </Field>
            </div>
          )}
          {last && (
            <div className="set-block__foot">
              {last.error ? (
                <span className="set-note set-note--down" role="status">
                  {t('backup.lastFailed', { when: fmt.rel(last.at), error: last.error })}
                </span>
              ) : (
                <span className="set-note" role="status">
                  {t('backup.lastOk', { when: fmt.rel(last.at), size: fmt.bytes(last.bytes ?? 0) })} <code>{last.file}</code>
                </span>
              )}
            </div>
          )}
        </Block>
        <SaveFoot dirty={s.dirty} busy={s.busy} />
      </form>
    </>
  )
}

/* ---------- Security › Users & sign-in ---------- */

function Access() {
  const { t } = useI18n()
  const s = useSettingsSection('auth')
  return (
    <>
      <SectionHead title={t('settings.access')} intro={t('set.accessIntro')} />
      <Users />
      {s.q.error ? <ErrorState error={s.q.error} onRetry={s.q.reload} /> : !s.draft || !s.q.data ? <FormSkeleton rows={3} /> : <SignInMethods s={s} publicUrl={s.q.data.general.publicUrl} />}
    </>
  )
}

function SignInMethods({ s, publicUrl }: { s: ReturnType<typeof useSettingsSection<'auth'>>; publicUrl: string }) {
  const { t } = useI18n()
  const copy = useCopy()
  const a = s.draft!
  const proxyUnsafe = a.proxy.enabled && !a.proxy.trustedIp.trim()
  const saved = s.q.data?.auth.proxy
  const sameHost = !!saved?.sameHost && saved.trustedIp === a.proxy.trustedIp
  // undefined keeps the saved secret; '' removes it.
  const keepsSecret = !!a.proxy.hasSecret && a.proxy.secret === undefined
  const secretHint = a.proxy.hasSecret && a.proxy.secret === '' ? t('access.proxySecretRemoved') : t(keepsSecret ? 'access.proxySecretSaved' : 'access.proxySecretHint', { header: 'X-Farranest-Proxy-Secret' })
  const callback = publicUrl ? `${publicUrl.replace(/\/+$/, '')}/api/v1/auth/oidc/callback` : ''
  const setOidc = (p: Partial<typeof a.oidc>) => s.setDraft({ ...a, oidc: { ...a.oidc, ...p } })
  const setProxy = (p: Partial<typeof a.proxy>) => s.setDraft({ ...a, proxy: { ...a.proxy, ...p } })
  return (
    <form onSubmit={s.save} noValidate>
      <Block title={t('set.oidc')} hint={t('access.oidcIntro')} control={<Switch checked={a.oidc.enabled} onChange={(v) => setOidc({ enabled: v })} label={t('access.oidcEnable')} />}>
        {a.oidc.enabled && (
          <div className="set-block__body form-grid">
            <Field label={t('access.issuer')} className="span-2">
              {(id) => <input id={id} className="input mono" placeholder="https://auth.home.arpa/application/o/farranest/" value={a.oidc.issuer} onChange={(e) => setOidc({ issuer: e.target.value })} />}
            </Field>
            <Field label={t('set.clientId')}>
              {(id) => <input id={id} className="input mono" value={a.oidc.clientId} onChange={(e) => setOidc({ clientId: e.target.value })} />}
            </Field>
            <Field label={t('set.clientSecret')} hint={a.oidc.hasSecret ? t('notif.tokenSaved') : undefined}>
              {(id, h) => <input id={id} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={a.oidc.hasSecret ? '••••••••' : undefined} value={a.oidc.secret ?? ''} onChange={(e) => setOidc({ secret: e.target.value })} />}
            </Field>
            <div className="field span-2">
              <span className="field__label">{t('set.redirectUrl')}</span>
              {callback ? (
                <span className="set-copy">
                  <code>{callback}</code>
                  <button type="button" className="icon-btn" aria-label={t('action.copy')} onClick={() => copy(callback)}>
                    <Copy />
                  </button>
                </span>
              ) : (
                <span className="field__error">
                  {t('set.redirectNeedsUrl')} <Link to="/settings/alerts">{t('settings.notifications')}</Link>
                </span>
              )}
            </div>
          </div>
        )}
        {a.oidc.enabled && (
          <Row label={t('access.oidcCreate')} hint={t('access.oidcCreateHint')}>
            <Switch checked={a.oidc.createAccounts} onChange={(v) => setOidc({ createAccounts: v })} label={t('access.oidcCreate')} />
          </Row>
        )}
        {a.oidc.enabled && a.oidc.createAccounts && (
          <div className="set-block__body">
            <div className="callout" data-tone="warn" role="status">
              <AlertTriangle aria-hidden="true" /> {t('access.oidcCreateOn')}
            </div>
          </div>
        )}
      </Block>
      <Block title={t('access.proxy')} hint={t('access.proxyIntro')} control={<Switch checked={a.proxy.enabled} onChange={(v) => setProxy({ enabled: v })} label={t('access.proxyEnable')} />}>
        {a.proxy.enabled && (
          <div className="set-block__body form-grid">
            <Field label={t('access.header')}>
              {(id) => <input id={id} className="input mono" placeholder="Remote-User" value={a.proxy.header} onChange={(e) => setProxy({ header: e.target.value })} />}
            </Field>
            <Field label={t('access.trustedIp')} hint={sameHost ? t('access.trustedIpSameHost') : t('access.trustedIpHint')} error={proxyUnsafe ? t('access.trustedIpMissing') : undefined}>
              {(id, h) => <input id={id} aria-describedby={h} aria-invalid={proxyUnsafe || undefined} className="input mono" placeholder="192.0.2.10" value={a.proxy.trustedIp} onChange={(e) => setProxy({ trustedIp: e.target.value })} />}
            </Field>
            <Field label={t('access.proxySecret')} hint={secretHint} className="span-2">
              {(id, h) => (
                <input
                  id={id}
                  aria-describedby={h}
                  type="password"
                  autoComplete="off"
                  className="input mono"
                  placeholder={keepsSecret ? '••••••••' : undefined}
                  value={a.proxy.secret ?? ''}
                  onChange={(e) => setProxy({ secret: e.target.value || undefined })}
                />
              )}
            </Field>
            {keepsSecret && (
              <button type="button" className="btn btn--sm" style={{ justifySelf: 'start' }} onClick={() => setProxy({ secret: '' })}>
                {t('access.proxySecretRemove')}
              </button>
            )}
            {!keepsSecret && !a.proxy.secret && (
              <div className="callout span-2" data-tone="warn" role="status">
                <AlertTriangle aria-hidden="true" /> {t('access.proxySecretNone')}
              </div>
            )}
          </div>
        )}
      </Block>
      <SaveFoot dirty={s.dirty} busy={s.busy} disabled={proxyUnsafe} label={t('set.saveSignIn')} />
    </form>
  )
}

function Users() {
  const { t } = useI18n()
  const { user: me } = useSession()
  const { confirm, toast } = useFeedback()
  const users = useQuery<User[]>('/users')
  const [adding, setAdding] = useState(false)
  const [nu, setNu] = useState({ username: '', pass: '', role: 'viewer' as 'admin' | 'viewer' })
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)

  const add = async (e: FormEvent) => {
    e.preventDefault()
    if (!nu.username.trim()) return setErr(t('form.required'))
    if (nu.pass && nu.pass.length < 10) return setErr(t('setup.pwShort'))
    setBusy(true)
    setErr('')
    try {
      await api.post('/users', { username: nu.username.trim(), password: nu.pass, role: nu.role })
      users.reload()
      invalidate('/audit')
      setAdding(false)
      setNu({ username: '', pass: '', role: 'viewer' })
      toast({ text: t('set.userAdded') })
    } catch (er) {
      setErr(er instanceof ApiError && er.code === 'weak_password' ? t('set.pwWeak') : errText(er, t))
    } finally {
      setBusy(false)
    }
  }
  const remove = async (u: User) => {
    if (!(await confirm({ title: t('set.deleteUserTitle', { name: u.username }), body: t('set.deleteUserBody'), action: t('set.deleteUser'), danger: true }))) return
    try {
      await api.del(`/users/${u.id}`)
      users.reload()
      invalidate('/audit')
      toast({ text: t('set.userDeleted', { name: u.username }) })
    } catch (er) {
      toast({ text: er instanceof ApiError && er.code === 'last_admin' ? t('set.lastAdmin') : errText(er, t), tone: 'error' })
    }
  }

  // The role already says what a viewer can do; scopes only earn a column when someone differs.
  const customScopes = (users.data ?? []).some((u) => u.role !== 'admin' && (u.scopes ?? ['read']).join() !== 'read')
  return (
    <Block
      title={t('access.users')}
      hint={t('access.usersIntro')}
      control={
        !adding && (
          <button type="button" className="btn btn--sm" onClick={() => setAdding(true)}>
            <UserPlus /> {t('set.addUser')}
          </button>
        )
      }
    >
      {adding && (
        <form className="set-block__body set-add" onSubmit={add} noValidate>
          <div className="set-add__fields">
            <Field label={t('login.user')}>
              {(id) => <input id={id} className="input" autoComplete="off" autoFocus value={nu.username} onChange={(e) => setNu({ ...nu, username: e.target.value })} />}
            </Field>
            <Field label={t('login.password')} hint={t('access.passwordExternal')}>
              {(id, h) => <input id={id} aria-describedby={h} className="input" type="password" autoComplete="new-password" value={nu.pass} onChange={(e) => setNu({ ...nu, pass: e.target.value })} />}
            </Field>
            <Field label={t('access.role')}>
              {(id) => (
                <select id={id} className="select" value={nu.role} onChange={(e) => setNu({ ...nu, role: e.target.value as 'admin' | 'viewer' })}>
                  <option value="viewer">{t('role.viewer')}</option>
                  <option value="admin">{t('role.admin')}</option>
                </select>
              )}
            </Field>
          </div>
          {err && (
            <p className="field__error" role="alert">
              {err}
            </p>
          )}
          <div className="row" style={{ justifyContent: 'flex-end' }}>
            <button type="button" className="btn btn--ghost" onClick={() => (setAdding(false), setErr(''))}>
              {t('action.cancel')}
            </button>
            <button className="btn" disabled={busy} aria-busy={busy}>
              {t('set.addUser')}
            </button>
          </div>
        </form>
      )}
      {users.error ? (
        <ErrorState error={users.error} onRetry={users.reload} />
      ) : (
        <div className="table-wrap set-table">
          <table className="table">
            <thead>
              <tr>
                <th>{t('access.user')}</th>
                <th>{t('access.role')}</th>
                {customScopes && <th>{t('apikeys.scopes')}</th>}
                <th>{t('set.twoStep')}</th>
                <th aria-label={t('set.actions')} />
              </tr>
            </thead>
            <tbody>
              {(users.data ?? []).map((u) => (
                <tr key={u.id}>
                  <td>
                    {u.username}
                    {u.id === me.id && <span className="badge badge--accent set-tag">{t('set.you')}</span>}
                  </td>
                  <td>{u.role === 'admin' ? t('role.admin') : t('role.viewer')}</td>
                  {customScopes && <td>{u.role === 'admin' ? <span className="faint">{t('set.allScopes')}</span> : <ScopeList scopes={u.scopes ?? ['read']} />}</td>}
                  <td>{u.totp ? t('common.on') : <span className="faint">{t('common.off')}</span>}</td>
                  <td data-align="end">
                    {u.id !== me.id && (
                      <button type="button" className="icon-btn" aria-label={t('set.deleteUserTitle', { name: u.username })} onClick={() => remove(u)}>
                        <Trash2 />
                      </button>
                    )}
                  </td>
                </tr>
              ))}
              {!users.data && (
                <tr>
                  <td colSpan={customScopes ? 5 : 4}>
                    <Skeleton />
                  </td>
                </tr>
              )}
            </tbody>
          </table>
        </div>
      )}
    </Block>
  )
}

/* ---------- Personal › About ---------- */

const SPONSORS_URL = 'https://github.com/sponsors/Farravid'
// Ko-fi has no page yet: set its URL here (and in README.md and .github/FUNDING.yml) and the link appears.
const KOFI_URL = ''

function About() {
  const { t } = useI18n()
  const { boot } = useSession()
  const nv = useQuery<NewVersion>('/system/new-version')
  return (
    <>
      <SectionHead title={t('settings.about')} intro={t('about.intro')} />
      <div className="panel set-gap">
        <Row label={t('about.version')} hint={nv.data?.newer ? t('about.newer', { v: nv.data.latest ?? '' }) : undefined}>
          <span className="num">{boot.version}</span>
          {nv.data?.newer && nv.data.url && (
            <a className="btn btn--sm" href={nv.data.url} target="_blank" rel="noopener noreferrer">
              {t('about.notes')}
            </a>
          )}
        </Row>
        <Row label={t('about.license')} hint={t('about.licenseHint')}>
          <a className="btn btn--sm" href="https://github.com/Farravid/farranest/blob/main/LICENSE" target="_blank" rel="noopener noreferrer">
            AGPL-3.0
          </a>
        </Row>
        <Row label={t('about.support')} hint={t('about.supportHint')}>
          <span className="row">
            <a className="btn btn--sm" href={SPONSORS_URL} target="_blank" rel="noopener noreferrer">
              {t('about.supportLink')}
            </a>
            {KOFI_URL && (
              <a className="btn btn--sm" href={KOFI_URL} target="_blank" rel="noopener noreferrer">
                Ko-fi
              </a>
            )}
          </span>
        </Row>
      </div>
    </>
  )
}

/* ---------- Security › Outgoing connections ---------- */

function OutboundSection() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { confirm } = useFeedback()
  const q = useQuery<Outbound[]>('/outbound')
  const s = useSettingsSection('airgap')
  const vc = useSettingsSection('versionCheck')
  const toggle = async (v: boolean) => {
    if (v) {
      const ok = await confirm({ title: t('outbound.airgapTitle'), body: t('outbound.airgapBody'), action: t('outbound.airgapOn') })
      if (!ok) return
    }
    s.setDraft(v)
    await s.save(undefined, v)
  }
  const active = (q.data ?? []).filter((o) => o.enabled && !o.blockedByAirgap).length
  // Monitor checks go to your own services, usually on your network: they are
  // listed (the page promises every destination) but folded at the end, so the
  // few connections that leave home stay in sight.
  const [showChecks, setShowChecks] = useState(false)
  const own = (q.data ?? []).filter((o) => !o.id.startsWith('uptime:'))
  const checks = (q.data ?? []).filter((o) => o.id.startsWith('uptime:'))
  const viaProxy = (q.data ?? []).some((o) => o.proxy)
  const cols = viaProxy ? 5 : 4
  const row = (o: Outbound) => (
    <tr key={o.id}>
      <td className="mono">{o.destination}</td>
      <td>{o.purpose}</td>
      {viaProxy && <td className="mono">{o.proxy ? t('outbound.viaProxy', { p: o.proxy }) : t('outbound.direct')}</td>}
      <td>
        {o.blockedByAirgap && o.enabled ? (
          <span className="badge" data-status="paused">
            {t('outbound.blocked')}
          </span>
        ) : o.enabled ? (
          <span className="muted">{t('outbound.active')}</span>
        ) : (
          <span className="faint">{t('common.off')}</span>
        )}
      </td>
      <td className="num" data-align="end">
        {o.lastContact ? fmt.rel(o.lastContact) : o.id.startsWith('uptime:') ? null : <span className="faint">{t('outbound.never')}</span>}
      </td>
    </tr>
  )
  return (
    <>
      <SectionHead title={t('settings.outbound')} intro={t('outbound.intro')} />
      <div className="panel set-gap">
        <Row label={t('outbound.airgap')} hint={t('outbound.airgapHint')}>
          {s.draft !== null ? <Switch checked={!!s.draft} disabled={!isAdmin || s.busy} onChange={toggle} label={t('outbound.airgap')} /> : <Skeleton w={40} h={22} />}
        </Row>
        <Row label={t('outbound.versionCheck')} hint={t('outbound.versionCheckHint')}>
          {vc.draft !== null ? (
            <Switch checked={!!vc.draft} disabled={!isAdmin || vc.busy} onChange={(v) => { vc.setDraft(v); void vc.save(undefined, v) }} label={t('outbound.versionCheck')} />
          ) : (
            <Skeleton w={40} h={22} />
          )}
        </Row>
      </div>
      <Block title={t('set.destinations')} hint={q.data ? t('set.destCount', { n: q.data.length, active }) : undefined} foot={<span className="set-note">{t('outbound.proxyNote')}</span>}>
        {q.error ? (
          <ErrorState error={q.error} onRetry={q.reload} />
        ) : q.data?.length === 0 ? (
          <EmptyState icon={<Globe />} title={t('outbound.emptyTitle')} body={t('outbound.emptyBody')} />
        ) : (
          <div className="table-wrap set-table">
            <table className="table">
              <thead>
                <tr>
                  <th>{t('outbound.dest')}</th>
                  <th>{t('outbound.purpose')}</th>
                  {viaProxy && <th>{t('outbound.route')}</th>}
                  <th>{t('outbound.state')}</th>
                  <th data-align="end">{t('outbound.last')}</th>
                </tr>
              </thead>
              <tbody>
                {own.map(row)}
                {checks.length > 0 && (
                  <Fragment>
                    <tr className="table__group">
                      <td colSpan={cols}>
                        <button type="button" className="ax-expand" aria-expanded={showChecks} onClick={() => setShowChecks((v) => !v)}>
                          <ChevronRight size={14} aria-hidden="true" />
                          {t('outbound.checks')} <span className="ctr-group-count">{checks.length}</span>
                        </button>
                      </td>
                    </tr>
                    {showChecks && checks.map(row)}
                  </Fragment>
                )}
                {!q.data &&
                  [0, 1, 2].map((i) => (
                    <tr key={i}>
                      <td colSpan={cols}>
                        <Skeleton />
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          </div>
        )}
      </Block>
    </>
  )
}

/* ---------- Security › Audit log ---------- */

type Who = 'all' | 'user' | 'apikey' | 'system'
const whoOf = (e: AuditEntry): Exclude<Who, 'all'> => (e.actorKind === 'apikey' || e.actor.startsWith('key:') ? 'apikey' : e.actorKind === 'system' ? 'system' : 'user')

function Audit() {
  const { t, fmt } = useI18n()
  const { isAdmin } = useSession()
  const { confirm, toast } = useFeedback()
  const q = useFeed<AuditEntry>('/audit', (e) => new Date(e.at).getTime())
  const [loading, setLoading] = useState(false)
  const [who, setWho] = useState<Who>('all')
  const counts = useMemo(() => {
    const c = { all: 0, user: 0, apikey: 0, system: 0 }
    for (const e of q.rows ?? []) {
      c.all++
      c[whoOf(e)]++
    }
    return c
  }, [q.rows])
  const undo = async (e: AuditEntry) => {
    const ok = await confirm({ title: t('audit.undoTitle'), body: t('audit.undoBody', { what: e.summary }), action: t('action.undo') })
    if (!ok) return
    try {
      await api.post(`/audit/${e.id}/undo`)
      q.change(e.id, { undoneAt: new Date().toISOString() })
      ;['/audit', '/services', '/monitors', '/discovered', '/maintenance', '/settings', '/uptime'].forEach((k) => invalidate(k))
      toast({ text: t('toast.undone') })
    } catch (err) {
      // E.g. an older settings change while a newer one is still in place.
      toast({ text: err instanceof ApiError && ['superseded', 'undo_failed'].includes(err.code) ? err.message : t('toast.undoFailed'), tone: 'error' })
    }
  }
  const loadMore = async () => {
    setLoading(true)
    try {
      await q.loadMore()
    } catch (err) {
      toast({ text: errText(err, t), tone: 'error' })
    } finally {
      setLoading(false)
    }
  }
  // Day bands, and a run of identical non-undoable entries (a login every few
  // minutes) folds into one row with a count.
  const rows = useMemo(() => {
    const out: { e: AuditEntry; n: number; day: string }[] = []
    for (const e of q.rows ?? []) {
      if (who !== 'all' && whoOf(e) !== who) continue
      const day = new Date(e.at).toDateString()
      const last = out[out.length - 1]
      if (last && last.day === day && !e.undoable && !last.e.undoable && last.e.actor === e.actor && last.e.summary === e.summary) last.n++
      else out.push({ e, n: 1, day })
    }
    return out
  }, [q.rows, who])
  const whoLabel: Record<Who, string> = { all: t('set.whoAll'), user: t('set.whoPeople'), apikey: t('set.whoKeys'), system: t('set.whoFarranest') }
  return (
    <>
      <SectionHead title={t('settings.audit')} intro={t('set.auditIntro')} />
      {q.rows && q.rows.length > 0 && (
        <div className="filter-tabs set-gap" role="group" aria-label={t('set.filterWho')}>
          {(['all', 'user', 'apikey', 'system'] as Who[])
            .filter((w) => w === 'all' || counts[w] > 0)
            .map((w) => (
              <button key={w} type="button" aria-pressed={who === w} onClick={() => setWho(w)}>
                {whoLabel[w]} <span className="count">{counts[w]}</span>
              </button>
            ))}
        </div>
      )}
      <Block>
        {q.error ? (
          <ErrorState error={q.error} onRetry={q.reload} />
        ) : q.rows?.length === 0 ? (
          <EmptyState icon={<History />} title={t('audit.emptyTitle')} body={t('audit.emptyBody')} />
        ) : (
          <div className="table-wrap set-table">
            <table className="table table--compact">
              <thead>
                <tr>
                  <th style={{ width: 88 }}>{t('set.when')}</th>
                  <th style={{ width: 160 }}>{t('set.who')}</th>
                  <th>{t('set.what')}</th>
                  <th aria-label={t('set.actions')} style={{ width: 96 }} />
                </tr>
              </thead>
              <tbody>
                {rows.map(({ e, n, day }, i) => (
                  <Fragment key={e.id}>
                    {(i === 0 || rows[i - 1].day !== day) && (
                      <tr className="table__group">
                        <td colSpan={4}>
                          {fmt.weekday(e.at)} {fmt.day(e.at)}
                        </td>
                      </tr>
                    )}
                  <tr data-undone={e.undoneAt ? '' : undefined}>
                    <td className="mono set-when">{fmt.time(e.at)}</td>
                    <td className="truncate">
                      {actorName(e, t)}
                      {whoOf(e) === 'apikey' && <span className="faint"> · {t('audit.viaKey')}</span>}
                    </td>
                    <td title={e.action}>
                      <span className="set-audit__what">{e.summary}</span>
                      {n > 1 && <span className="faint"> · ×{n}</span>}
                      {e.undoneAt && <span className="faint"> · {t('audit.undone', { when: fmt.rel(e.undoneAt) })}</span>}
                    </td>
                    <td data-align="end">
                      {isAdmin && e.undoable && !e.undoneAt && (
                        <button className="btn btn--sm btn--ghost" onClick={() => undo(e)}>
                          <RotateCcw /> {t('action.undo')}
                        </button>
                      )}
                    </td>
                  </tr>
                  </Fragment>
                ))}
                {!q.rows &&
                  [0, 1, 2, 3].map((i) => (
                    <tr key={i}>
                      <td colSpan={4}>
                        <Skeleton />
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
            {q.more && (
              <div className="ax-more">
                <button className="btn btn--sm btn--ghost" disabled={loading} aria-busy={loading} onClick={loadMore}>
                  {t('ax.loadMore')}
                </button>
              </div>
            )}
          </div>
        )}
      </Block>
    </>
  )
}

/* ---------- Developers › API keys ---------- */

function ScopeList({ scopes }: { scopes: Scope[] }) {
  const { t } = useI18n()
  return (
    <span className="set-scopes">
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

type NewKey = { key: ApiKey; token: string }

function ApiKeys() {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const copy = useCopy()
  const q = useQuery<ApiKey[]>('/apikeys')
  const [creating, setCreating] = useState(false)
  const [name, setName] = useState('')
  const [scopes, setScopes] = useState<Scope[]>(['read', 'logs'])
  const [expires, setExpires] = useState('')
  const [both, setBoth] = useState(false)
  const [err, setErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [fresh, setFresh] = useState<NewKey | null>(null)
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
      const res = await api.post<NewKey>('/apikeys', {
        name: name.trim(),
        scopes,
        expiresAt: expires ? endOfDay(expires).toISOString() : undefined,
        allowRestartWithDestructive: conflict ? true : undefined,
      })
      setFresh(res)
      setCreating(false)
      setName('')
      setScopes(['read', 'logs'])
      setBoth(false)
      setExpires('')
      q.reload()
      invalidate('/audit')
    } catch (er) {
      setErr(errText(er, t))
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
    } catch (er) {
      toast({ text: errText(er, t), tone: 'error' })
    }
  }

  const expired = (k: ApiKey) => !!k.expiresAt && new Date(k.expiresAt).getTime() < Date.now()

  return (
    <>
      <SectionHead
        title={t('settings.apikeys')}
        intro={t('apikeys.intro')}
        actions={
          !creating && (
            <button className="btn btn--primary" onClick={() => (setCreating(true), setFresh(null))}>
              <Plus /> {t('apikeys.new')}
            </button>
          )
        }
      />
      {fresh && (
        <Block
          className="set-token"
          title={t('apikeys.tokenTitle', { name: fresh.key.name })}
          hint={t('apikeys.tokenOnce')}
          control={
            <button className="btn btn--sm btn--ghost" onClick={() => setFresh(null)}>
              {t('apikeys.tokenSaved')}
            </button>
          }
        >
          <div className="set-block__body stack" style={{ gap: 'var(--s-4)' }}>
            <span className="set-copy">
              <code>{fresh.token}</code>
              <button type="button" className="btn btn--sm" onClick={() => copy(fresh.token)}>
                <Copy /> {t('action.copy')}
              </button>
            </span>
            <div className="stack" style={{ gap: 'var(--s-2)' }}>
              <span className="field__label">{t('mcp.connectWithKey')}</span>
              <McpSnippets token={fresh.token} />
            </div>
          </div>
        </Block>
      )}
      {creating && (
        <form className="panel set-block" onSubmit={create} noValidate>
          <div className="set-block__head">
            <div className="set-block__title">
              <h3>{t('apikeys.new')}</h3>
            </div>
          </div>
          <div className="set-block__body stack" style={{ gap: 'var(--s-5)' }}>
            <div className="form-grid">
              <Field label={t('form.name')} hint={t('apikeys.nameHint')}>
                {(id, d) => <input id={id} aria-describedby={d} className="input" value={name} onChange={(e) => setName(e.target.value)} autoFocus placeholder="n8n" />}
              </Field>
              <Field label={t('apikeys.expires')} hint={t('apikeys.expiresHint')}>
                {(id, d) => <input id={id} aria-describedby={d} type="date" className="input num" value={expires} onChange={(e) => setExpires(e.target.value)} />}
              </Field>
            </div>
            <fieldset className="set-fieldset">
              <legend className="field__label">{t('apikeys.scopes')}</legend>
              <div className="row set-presets">
                <span className="faint">{t('apikeys.presets')}</span>
                {PRESETS.map((p) => (
                  <button type="button" key={p.key} className="btn btn--sm btn--ghost" aria-pressed={same(p.scopes, scopes)} onClick={() => setScopes(p.scopes)}>
                    {t(p.key)}
                  </button>
                ))}
              </div>
              <div className="set-scope-grid">
                {SCOPES.map((sc) => (
                  <label key={sc} className="set-scope">
                    <input type="checkbox" checked={scopes.includes(sc)} onChange={() => toggle(sc)} />
                    <span>
                      <strong>{t(`scope.${sc}`)}</strong>
                      <span className="field__hint">{t(`scope.${sc}.hint`)}</span>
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
          <div className="set-block__foot row" style={{ justifyContent: 'flex-end' }}>
            <button type="button" className="btn btn--ghost" onClick={() => (setCreating(false), setErr(''))}>
              {t('action.cancel')}
            </button>
            <button className="btn btn--primary" disabled={busy || (conflict && !both)} aria-busy={busy}>
              {t('apikeys.create')}
            </button>
          </div>
        </form>
      )}
      <Block>
        {q.error ? (
          <ErrorState error={q.error} onRetry={q.reload} />
        ) : q.data?.length === 0 ? (
          <EmptyState icon={<KeySquare />} title={t('apikeys.emptyTitle')} body={t('apikeys.emptyBody')} />
        ) : (
          <div className="table-wrap set-table">
            <table className="table">
              <thead>
                <tr>
                  <th>{t('form.name')}</th>
                  <th>{t('apikeys.scopes')}</th>
                  <th data-align="end">{t('apikeys.lastUsed')}</th>
                  <th data-align="end">{t('set.expiresCol')}</th>
                  <th aria-label={t('set.actions')} />
                </tr>
              </thead>
              <tbody>
                {(q.data ?? []).map((k) => (
                  <tr key={k.id}>
                    <td>
                      {k.name} <span className="faint mono set-prefix">farranest_{k.prefix}_…</span>
                    </td>
                    <td>
                      <ScopeList scopes={k.scopes} />
                    </td>
                    <td className="num" data-align="end">
                      {k.lastUsedAt ? fmt.rel(k.lastUsedAt) : <span className="faint">{t('outbound.never')}</span>}
                    </td>
                    <td className="num" data-align="end">
                      {!k.expiresAt ? (
                        <span className="faint">{t('set.noExpiry')}</span>
                      ) : expired(k) ? (
                        <span className="badge" data-status="down">
                          {t('set.expired')}
                        </span>
                      ) : (
                        fmt.day(k.expiresAt)
                      )}
                    </td>
                    <td data-align="end">
                      <button className="icon-btn" aria-label={t('apikeys.revokeTitle', { name: k.name })} title={t('apikeys.revoke')} onClick={() => revoke(k)}>
                        <Trash2 />
                      </button>
                    </td>
                  </tr>
                ))}
                {!q.data &&
                  [0, 1].map((i) => (
                    <tr key={i}>
                      <td colSpan={5}>
                        <Skeleton />
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          </div>
        )}
      </Block>
    </>
  )
}
