import { AlertTriangle, ArrowRight, Check, Info, KeyRound, Send } from 'lucide-react'
import { useEffect, useState, type FormEvent, type ReactNode } from 'react'
import { api, ApiError, setCsrf } from '../api/client'
import type { Bootstrap, DiscoveryProvider, User, AiConnection } from '../api/types'
import { Field, Segmented } from '../components/ui'
import { useI18n, type Lang } from '../i18n'
import { FarranestMark } from '../lib/icons'
import { navigate } from '../lib/router'
import { resumeStep, setupStepKey, type SetupStep } from '../lib/setupStep'
import { ConnectionForm } from './AiConnections'

function AuthFrame({ children, wide }: { children: ReactNode; wide?: boolean }) {
  return (
    <main className="auth">
      <div className={`auth__col${wide ? ' auth__col--wide' : ''}`}>
        <div className="auth__brand">
          <FarranestMark />
          Farranest
        </div>
        <div className="auth__card">{children}</div>
      </div>
    </main>
  )
}

function ErrorCallout({ children }: { children: ReactNode }) {
  return (
    <div className="callout" data-tone="error" role="alert">
      <AlertTriangle />
      <span>{children}</span>
    </div>
  )
}

export function Login({ boot, onLogin }: { boot: Bootstrap; onLogin: (u: User) => void }) {
  const { t } = useI18n()
  const [form, setForm] = useState({ username: '', password: '', totp: '' })
  const [needTotp, setNeedTotp] = useState(false)
  // The OIDC callback comes back to /#/login?error=<code>.
  const [error, setError] = useState(() => {
    const code = new URLSearchParams(window.location.hash.split('?')[1]).get('error')
    return code === 'oidc_no_account' ? t('login.oidcNoAccount') : code === 'oidc' ? t('login.oidcFailed') : ''
  })
  const [busy, setBusy] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      const res = await api.post<{ user: User; csrf: string }>('/auth/login', needTotp ? form : { username: form.username, password: form.password })
      setCsrf(res.csrf)
      if (window.location.hash.startsWith('#/login')) navigate('/', true)
      onLogin(res.user)
    } catch (err) {
      if (err instanceof ApiError && err.code === 'totp_required') setNeedTotp(true)
      else if (err instanceof ApiError && err.status === 429) setError(t('login.rateLimited', { s: Math.ceil((err.retryAfter ?? 60) / 60) }))
      else if (err instanceof ApiError && err.status === 401) setError(needTotp ? t('login.badTotp') : t('login.bad'))
      else setError(t('error.network.body'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <AuthFrame>
      <h1>{t('login.title')}</h1>
      <p className="auth__lead">{t('login.lead')}</p>
      <form className="stack" onSubmit={submit}>
        {!needTotp ? (
          <>
            <Field label={t('login.user')}>
              {(id) => <input id={id} className="input" autoComplete="username" autoFocus value={form.username} onChange={(e) => setForm({ ...form, username: e.target.value })} required />}
            </Field>
            <Field label={t('login.password')}>
              {(id) => <input id={id} className="input" type="password" autoComplete="current-password" value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} required />}
            </Field>
          </>
        ) : (
          <Field label={t('login.totp')} hint={t('login.totpHint')}>
            {(id, d) => (
              <input id={id} aria-describedby={d} className="input num" inputMode="numeric" autoComplete="one-time-code" autoFocus maxLength={6} value={form.totp} onChange={(e) => setForm({ ...form, totp: e.target.value.replace(/\D/g, '') })} />
            )}
          </Field>
        )}
        {boot.cookieWarning && <ErrorCallout>{t('login.cookieWarning')}</ErrorCallout>}
        {error && <ErrorCallout>{error}</ErrorCallout>}
        <button className="btn btn--primary btn--block" disabled={busy} aria-busy={busy}>
          {t('login.submit')}
        </button>
        {needTotp && (
          <button type="button" className="btn btn--ghost btn--block" onClick={() => (setNeedTotp(false), setError(''), setForm({ ...form, totp: '' }))}>
            {t('auth.otherAccount')}
          </button>
        )}
        {!needTotp && boot.authMethods.oidc && (
          <a className="btn btn--block" href="api/v1/auth/oidc/start">
            <KeyRound /> {t('login.oidc')}
          </a>
        )}
        {boot.demo && (
          <div className="callout">
            <Info />
            <span>{t('login.demo')}</span>
          </div>
        )}
      </form>
    </AuthFrame>
  )
}

function strength(pw: string) {
  let s = 0
  if (pw.length >= 10) s++
  if (pw.length >= 16) s++
  if (/[A-Z]/.test(pw) && /[a-z]/.test(pw)) s++
  if (/\d/.test(pw) && /[^A-Za-z0-9]/.test(pw)) s++
  return pw.length < 10 ? Math.min(s, 1) : s
}

type Step = SetupStep
const STEPS: Step[] = ['admin', 'docker', 'ntfy', 'ai']

export function Setup({ startAt, onFinish }: { startAt: Step; onFinish: () => Promise<void> }) {
  const { t, lang, setLang } = useI18n()
  const [step, setStep] = useState<Step>(() => resumeStep(startAt, localStorage.getItem(setupStepKey)))
  const [aiConn, setAiConn] = useState<AiConnection>()
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [admin, setAdmin] = useState({ username: 'admin', password: '', confirm: '' })
  const [docker, setDocker] = useState({ endpoint: 'tcp://socket-proxy:2375', result: null as DiscoveryProvider | null })
  const [ntfy, setNtfy] = useState({ server: 'https://ntfy.sh', topic: '', token: '', tested: false })

  useEffect(() => {
    if (step !== 'admin') localStorage.setItem(setupStepKey, step)
  }, [step])
  // Back on the Docker step after a reload: a connection already tested
  // still counts, so Continue does not wait for another test.
  useEffect(() => {
    if (step !== 'docker' || startAt === 'admin') return
    api
      .get<DiscoveryProvider[]>('/discovery/providers')
      .then((list) => {
        const p = list.find((x) => x.kind === 'docker')
        if (p?.enabled && p.status === 'ok') setDocker((d) => (d.result ? d : { endpoint: p.endpoint, result: p }))
      })
      .catch(() => {})
  }, [step, startAt])

  const idx = STEPS.indexOf(step)
  const next = () => {
    setError('')
    setStep(STEPS[idx + 1] ?? 'done')
  }
  const run = async (fn: () => Promise<void>) => {
    setBusy(true)
    setError('')
    try {
      await fn()
    } catch (err) {
      setError(err instanceof ApiError && err.message && err.message !== err.code ? err.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }

  const createAdmin = (e: FormEvent) => {
    e.preventDefault()
    if (admin.password.length < 10) return setError(t('setup.pwShort'))
    if (admin.password !== admin.confirm) return setError(t('setup.pwMismatch'))
    void run(async () => {
      const res = await api.post<{ user: User; csrf: string }>('/setup/admin', { username: admin.username, password: admin.password, language: lang })
      setCsrf(res.csrf)
      next()
    })
  }
  const testDocker = () =>
    run(async () => {
      await api.put(`/discovery/providers/docker`, { enabled: true, endpoint: docker.endpoint })
      await api.post('/discovery/scan')
      const list = await api.get<DiscoveryProvider[]>('/discovery/providers')
      setDocker((d) => ({ ...d, result: list.find((p) => p.kind === 'docker') ?? null }))
    })
  const saveNtfy = (send: boolean) =>
    run(async () => {
      await api.put('/settings/notifications', {
        ntfy: { enabled: true, server: ntfy.server, topic: ntfy.topic, token: ntfy.token || undefined, hasToken: false, clickBaseUrl: window.location.origin },
        webhook: { enabled: false, url: '', hasSecret: false },
        heartbeat: { enabled: false, url: '', interval: 300 },
      })
      if (send) {
        await api.post('/settings/notifications/test', { channel: 'ntfy' })
        setNtfy((n) => ({ ...n, tested: true }))
      } else next()
    })
  // The first connection is the default; saving it turns the AI on.
  const enableAi = () =>
    run(async () => {
      await api.put('/settings/ai', { enabled: true })
      next()
    })
  const finish = () =>
    run(async () => {
      await api.post('/setup/complete')
      localStorage.removeItem(setupStepKey)
      await onFinish()
    })

  const labels: Record<Step, string> = { admin: t('setup.s.admin'), docker: 'Docker', ntfy: t('setup.s.ntfy'), ai: t('setup.s.ai'), done: '' }

  return (
    <AuthFrame wide>
      {step !== 'done' && (
        <ol className="steps" aria-label={t('setup.progress')}>
          {STEPS.map((s, i) => (
            <li key={s} data-state={i < idx ? 'done' : i === idx ? 'current' : undefined} aria-current={i === idx ? 'step' : undefined}>
              {labels[s]}
            </li>
          ))}
        </ol>
      )}

      {step === 'admin' && (
        <form className="stack" onSubmit={createAdmin}>
          <h1>{t('setup.adminTitle')}</h1>
          <p className="auth__lead">
            {t('setup.adminLead')}
          </p>
          <div className="field">
            <span className="field__label">{t('settings.language')}</span>
            <Segmented<Lang>
              label={t('settings.language')}
              value={lang}
              onChange={setLang}
              options={[
                { value: 'es', label: 'Español' },
                { value: 'en', label: 'English' },
              ]}
            />
          </div>
          <Field label={t('login.user')}>
            {(id) => <input id={id} className="input" autoComplete="username" value={admin.username} onChange={(e) => setAdmin({ ...admin, username: e.target.value })} required />}
          </Field>
          <Field label={t('login.password')} hint={t('setup.pwHint')}>
            {(id, d) => (
              <>
                <input id={id} aria-describedby={d} className="input" type="password" autoComplete="new-password" autoFocus value={admin.password} onChange={(e) => setAdmin({ ...admin, password: e.target.value })} required />
                <div className="strength" data-score={strength(admin.password)} aria-hidden="true">
                  <span />
                  <span />
                  <span />
                  <span />
                </div>
              </>
            )}
          </Field>
          <Field label={t('setup.pwConfirm')}>
            {(id) => <input id={id} className="input" type="password" autoComplete="new-password" value={admin.confirm} onChange={(e) => setAdmin({ ...admin, confirm: e.target.value })} required />}
          </Field>
          {error && <ErrorCallout>{error}</ErrorCallout>}
          <button className="btn btn--primary btn--block" disabled={busy} aria-busy={busy}>
            {t('setup.createAdmin')} <ArrowRight />
          </button>
        </form>
      )}

      {step === 'docker' && (
        <div className="stack">
          <h1>{t('setup.dockerTitle')}</h1>
          <p className="auth__lead">
            {t('setup.dockerLead')}
          </p>
          <Field label={t('setup.dockerEndpoint')} hint={t('setup.dockerHint')}>
            {(id, d) => <input id={id} aria-describedby={d} className="input mono" value={docker.endpoint} onChange={(e) => setDocker({ ...docker, endpoint: e.target.value, result: null })} />}
          </Field>
          {docker.result &&
            (docker.result.status === 'ok' ? (
              <div className="callout">
                <Check />
                <span>{docker.result.found > 0 ? t('setup.dockerOk', { n: docker.result.found }) : t('setup.dockerNone')}</span>
              </div>
            ) : (
              <ErrorCallout>{docker.result.error ?? t('setup.dockerFail')}</ErrorCallout>
            ))}
          {error && <ErrorCallout>{error}</ErrorCallout>}
          <div className="row">
            <button className="btn btn--ghost" onClick={next}>
              {t('setup.skip')}
            </button>
            <span className="spacer" />
            <button className="btn" onClick={testDocker} disabled={busy} aria-busy={busy}>
              {t('setup.test')}
            </button>
            <button className="btn btn--primary" onClick={next} disabled={docker.result?.status !== 'ok'}>
              {t('setup.continue')} <ArrowRight />
            </button>
          </div>
        </div>
      )}

      {step === 'ntfy' && (
        <div className="stack">
          <h1>{t('setup.ntfyTitle')}</h1>
          <p className="auth__lead">
            {t('setup.ntfyLead')}
          </p>
          <div className="form-grid">
            <Field label={t('notif.server')}>
              {(id) => <input id={id} className="input mono" value={ntfy.server} onChange={(e) => setNtfy({ ...ntfy, server: e.target.value })} />}
            </Field>
            <Field label={t('notif.topic')} hint={t('notif.topicHint')}>
              {(id, d) => <input id={id} aria-describedby={d} className="input mono" value={ntfy.topic} onChange={(e) => setNtfy({ ...ntfy, topic: e.target.value })} />}
            </Field>
            <Field label={t('notif.token')} hint={t('notif.tokenHint')} className="span-2">
              {(id, d) => <input id={id} aria-describedby={d} type="password" autoComplete="off" className="input mono" value={ntfy.token} onChange={(e) => setNtfy({ ...ntfy, token: e.target.value })} />}
            </Field>
          </div>
          {ntfy.tested && (
            <div className="callout">
              <Check />
              <span>{t('setup.ntfySent')}</span>
            </div>
          )}
          {error && <ErrorCallout>{error}</ErrorCallout>}
          <div className="row">
            <button className="btn btn--ghost" onClick={next}>
              {t('setup.skip')}
            </button>
            <span className="spacer" />
            <button className="btn" onClick={() => saveNtfy(true)} disabled={busy || !ntfy.topic}>
              <Send /> {t('notif.test')}
            </button>
            <button className="btn btn--primary" onClick={() => saveNtfy(false)} disabled={busy || !ntfy.topic}>
              {t('setup.continue')} <ArrowRight />
            </button>
          </div>
        </div>
      )}

      {step === 'ai' && (
        <div className="stack">
          <h1>{t('setup.aiTitle')}</h1>
          <p className="auth__lead">
            {t('setup.aiLead')}
          </p>
          {/* Once created, a retry updates that connection: creating it again is refused by its name. */}
          <ConnectionForm
            c={aiConn}
            onSaved={(c) => {
              setAiConn(c)
              enableAi()
            }}
            onCancel={next}
            cancelLabel={t('setup.aiLater')}
            submitLabel={t('setup.continue')}
          />
          {error && <ErrorCallout>{error}</ErrorCallout>}
        </div>
      )}

      {step === 'done' && (
        <div className="stack">
          <h1>{t('setup.doneTitle')}</h1>
          <p className="auth__lead">
            {t('setup.doneLead')}
          </p>
          {error && <ErrorCallout>{error}</ErrorCallout>}
          <button className="btn btn--primary btn--block" onClick={finish} disabled={busy} aria-busy={busy}>
            {t('setup.open')} <ArrowRight />
          </button>
        </div>
      )}
    </AuthFrame>
  )
}
