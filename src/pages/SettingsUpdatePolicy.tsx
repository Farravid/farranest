import { AlertTriangle, Plus, Trash2 } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { GitProvider, UpdateMode, UpdateSettings } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Forbidden, Skeleton, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { useSession } from '../session'

// Settings › Update policy.
const DAYS = [1, 2, 3, 4, 5, 6, 7]

export function UpdatesSettingsSection() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const { isAdmin } = useSession()
  const q = useQuery<UpdateSettings>('/settings/updates')
  const [d, setD] = useState<UpdateSettings | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  useEffect(() => {
    if (q.data && !d) setD(q.data)
  }, [q.data, d])
  if (!isAdmin) return <Forbidden />
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!d)
    return (
      <div className="panel">
        <div className="panel__body stack">
          <Skeleton w="30%" />
          <Skeleton h={80} />
        </div>
      </div>
    )

  const save = async (e?: FormEvent) => {
    e?.preventDefault()
    const badWin = d.windows.find((w) => !/^\d{2}:\d{2}$/.test(w.from) || !/^\d{2}:\d{2}$/.test(w.to) || w.days.length === 0)
    if (badWin) return setErr(t('updset.err.window'))
    if (d.git.url && !/^https?:\/\//.test(d.git.url)) return setErr(t('form.invalidUrl'))
    setErr('')
    setBusy(true)
    try {
      const next = await api.put<UpdateSettings>('/settings/updates', d)
      setQueryData('/settings/updates', next)
      setD(next)
      invalidate('/updates')
      invalidate('/outbound')
      toast({ text: t('settings.saved'), undo: { action: 'settings.updates', target: 'updates' } })
    } catch (er) {
      setErr(er instanceof ApiError && er.message !== er.code ? er.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }
  const setRepo = (i: number, patch: Partial<UpdateSettings['git']['repos'][number]>) =>
    setD({ ...d, git: { ...d.git, repos: d.git.repos.map((r, k) => (k === i ? { ...r, ...patch } : r)) } })
  const setReg = (i: number, patch: Partial<UpdateSettings['registries'][number]>) =>
    setD({ ...d, registries: d.registries.map((r, k) => (k === i ? { ...r, ...patch } : r)) })
  const setWin = (i: number, patch: Partial<UpdateSettings['windows'][number]>) =>
    setD({ ...d, windows: d.windows.map((w, k) => (k === i ? { ...w, ...patch } : w)) })

  return (
    <form onSubmit={save} noValidate>
      <section className="section">
        <h2>{t('settings.updates')}</h2>
        <p>{t('updset.intro')}</p>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('updset.enabled')}</strong>
              <span>{t('updset.enabledHint')}</span>
            </div>
            <Switch checked={d.enabled} onChange={(v) => setD({ ...d, enabled: v })} label={t('updset.enabled')} />
          </div>
          <div className="panel__body form-grid" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('updset.every')} hint={t('updset.everyHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={30} className="input num" value={d.checkEveryMinutes} onChange={(e) => setD({ ...d, checkEveryMinutes: Number(e.target.value) })} />}
            </Field>
            <Field label={t('upd.minAge')} hint={t('upd.minAgeHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={0} max={60} className="input num" value={d.minAgeDays} onChange={(e) => setD({ ...d, minAgeDays: Number(e.target.value) })} />}
            </Field>
            <Field label={t('upd.verify')} hint={t('updset.verifyHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={60} className="input num" value={d.verifySeconds} onChange={(e) => setD({ ...d, verifySeconds: Number(e.target.value) })} />}
            </Field>
            <Field label={t('updset.deploy')} hint={t('updset.deployHint')}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="number" min={60} className="input num" value={d.deployTimeoutSeconds} onChange={(e) => setD({ ...d, deployTimeoutSeconds: Number(e.target.value) })} />}
            </Field>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.windows')}</h2>
        <p>{t('updset.windowsIntro')}</p>
        <div className="panel">
          {d.windows.map((w, i) => (
            <div className="setting-row" key={i} style={{ flexWrap: 'wrap' }}>
              <div className="day-picker" role="group" aria-label={t('updset.days')}>
                {DAYS.map((day) => (
                  <button
                    type="button"
                    key={day}
                    aria-pressed={w.days.includes(day)}
                    onClick={() => setWin(i, { days: w.days.includes(day) ? w.days.filter((x) => x !== day) : [...w.days, day].sort() })}
                  >
                    {t(`updset.day.${day}` as Key)}
                  </button>
                ))}
              </div>
              <label className="row">
                <span className="faint">{t('updset.from')}</span>
                <input type="time" className="input num" style={{ width: 110 }} value={w.from} onChange={(e) => setWin(i, { from: e.target.value })} />
              </label>
              <label className="row">
                <span className="faint">{t('updset.to')}</span>
                <input type="time" className="input num" style={{ width: 110 }} value={w.to} onChange={(e) => setWin(i, { to: e.target.value })} />
              </label>
              <button type="button" className="icon-btn" aria-label={t('updset.removeWindow')} onClick={() => setD({ ...d, windows: d.windows.filter((_, k) => k !== i) })}>
                <Trash2 />
              </button>
            </div>
          ))}
          {d.windows.length === 0 && <p className="panel__body muted">{t('updset.noWindows')}</p>}
          <div className="panel__foot">
            <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, windows: [...d.windows, { days: [1, 2, 3, 4, 5, 6, 7], from: '03:00', to: '06:00' }] })}>
              <Plus /> {t('updset.addWindow')}
            </button>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.git')}</h2>
        <p>{t('updset.gitIntro')}</p>
        <div className="panel">
          <div className="panel__body stack">
            <div className="field">
              <span className="field__label" id="mode-label">
                {t('updset.mode')}
              </span>
              <div className="mode-options" role="radiogroup" aria-labelledby="mode-label">
                {(['commit', 'pr', 'pr_automerge'] as UpdateMode[]).map((m) => (
                  <label key={m} className="mode-option" data-checked={d.defaultMode === m || undefined}>
                    <input type="radio" name="mode" checked={d.defaultMode === m} onChange={() => setD({ ...d, defaultMode: m })} />
                    <span>
                      <strong>{t(`upd.mode.${m}` as Key)}</strong>
                      <span className="field__hint" style={{ display: 'block' }}>
                        {t(`updset.modeHint.${m}` as Key)}
                      </span>
                    </span>
                  </label>
                ))}
              </div>
            </div>
            <div className="form-grid">
              <Field label={t('updset.provider')}>
                {(fid) => (
                  <select id={fid} className="select" value={d.git.provider} onChange={(e) => setD({ ...d, git: { ...d.git, provider: e.target.value as GitProvider, url: '', token: undefined } })}>
                    <option value="gitea">{t('updset.provider.gitea')}</option>
                    <option value="github">{t('updset.provider.github')}</option>
                  </select>
                )}
              </Field>
              <Field label={t('updset.gitUrl')} hint={d.git.provider === 'github' ? t('updset.gitUrlGithubHint') : undefined}>
                {(fid) => <input id={fid} className="input mono" placeholder={d.git.provider === 'github' ? 'https://api.github.com' : 'https://git.home.arpa'} value={d.git.url} onChange={(e) => setD({ ...d, git: { ...d.git, url: e.target.value } })} />}
              </Field>
              <Field label={t('updset.gitToken')} hint={d.git.hasToken ? t('notif.tokenSaved') : t('updset.gitTokenHint')}>
                {(fid, h) => (
                  <input id={fid} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={d.git.hasToken ? '••••••••' : ''} value={d.git.token ?? ''} onChange={(e) => setD({ ...d, git: { ...d.git, token: e.target.value } })} />
                )}
              </Field>
            </div>
          </div>
          <div className="table-wrap" style={{ borderTop: '1px solid var(--line)' }}>
            <table className="table">
              <thead>
                <tr>
                  <th>{t('updset.repo')}</th>
                  <th>{t('updset.branch')}</th>
                  <th>{t('updset.hostPath')}</th>
                  <th>{t('updset.repoPath')}</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {d.git.repos.map((r, i) => (
                  <tr key={i}>
                    <td>
                      <input className="input mono" aria-label={t('updset.repo')} placeholder="alex/homelab" value={r.repo} onChange={(e) => setRepo(i, { repo: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.branch')} style={{ width: 100 }} value={r.branch} onChange={(e) => setRepo(i, { branch: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.hostPath')} placeholder="/srv/stacks" value={r.hostPath} onChange={(e) => setRepo(i, { hostPath: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.repoPath')} placeholder="stacks" value={r.repoPath} onChange={(e) => setRepo(i, { repoPath: e.target.value })} />
                    </td>
                    <td>
                      <button type="button" className="icon-btn" aria-label={t('updset.removeRepo')} onClick={() => setD({ ...d, git: { ...d.git, repos: d.git.repos.filter((_, k) => k !== i) } })}>
                        <Trash2 />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="panel__foot row">
            <span className="faint" style={{ flex: 1, fontSize: 'var(--text-sm)' }}>
              {t('updset.repoHint')}
            </span>
            <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, git: { ...d.git, repos: [...d.git.repos, { repo: '', branch: 'main', hostPath: '', repoPath: '' }] } })}>
              <Plus /> {t('updset.addRepo')}
            </button>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.registries')}</h2>
        <p>{t('updset.registriesIntro')}</p>
        <div className="panel">
          {d.registries.map((r, i) => (
            <div className="setting-row" key={i} style={{ flexWrap: 'wrap' }}>
              <input className="input mono" style={{ flex: '1 1 160px' }} aria-label={t('updset.regHost')} placeholder="ghcr.io" value={r.host} onChange={(e) => setReg(i, { host: e.target.value })} />
              <input className="input" style={{ flex: '1 1 140px' }} aria-label={t('updset.regUser')} placeholder={t('updset.regUser')} value={r.username} onChange={(e) => setReg(i, { username: e.target.value })} />
              <input
                className="input mono"
                type="password"
                autoComplete="off"
                style={{ flex: '1 1 160px' }}
                aria-label={t('updset.regPassword')}
                placeholder={r.hasPassword ? '••••••••' : t('updset.regPassword')}
                value={r.password ?? ''}
                onChange={(e) => setReg(i, { password: e.target.value })}
              />
              <button type="button" className="icon-btn" aria-label={t('updset.removeRegistry')} onClick={() => setD({ ...d, registries: d.registries.filter((_, k) => k !== i) })}>
                <Trash2 />
              </button>
            </div>
          ))}
          {d.registries.length === 0 && <p className="panel__body muted">{t('updset.noRegistries')}</p>}
          <div className="panel__foot">
            <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, registries: [...d.registries, { host: '', username: '', hasPassword: false }] })}>
              <Plus /> {t('updset.addRegistry')}
            </button>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('updset.notes')}</h2>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('updset.github')}</strong>
              <span>{t('updset.githubHint')}</span>
            </div>
            <Switch checked={d.releaseNotes.github} onChange={(v) => setD({ ...d, releaseNotes: { ...d.releaseNotes, github: v } })} label={t('updset.github')} />
          </div>
          <div className="panel__body" style={{ borderTop: '1px solid var(--line)' }}>
            <Field label={t('updset.githubToken')} hint={d.releaseNotes.hasGithubToken ? t('notif.tokenSaved') : t('updset.githubTokenHint')}>
              {(fid, h) => (
                <input
                  id={fid}
                  aria-describedby={h}
                  type="password"
                  autoComplete="off"
                  className="input mono"
                  placeholder={d.releaseNotes.hasGithubToken ? '••••••••' : 'github_pat_…'}
                  value={d.releaseNotes.githubToken ?? ''}
                  onChange={(e) => setD({ ...d, releaseNotes: { ...d.releaseNotes, githubToken: e.target.value } })}
                />
              )}
            </Field>
          </div>
        </div>
      </section>

      <section className="section">
        <h2>{t('upd.source.inplace')}</h2>
        <div className="panel">
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('updset.inPlace')}</strong>
              <span>{t('updset.inPlaceHint')}</span>
            </div>
            <Switch checked={d.inPlace} onChange={(v) => setD({ ...d, inPlace: v })} label={t('updset.inPlace')} />
          </div>
          {d.inPlace && (
            <div className="panel__foot">
              <div className="callout" data-tone="error">
                <AlertTriangle />
                <span>{t('updset.inPlaceWarn')}</span>
              </div>
            </div>
          )}
        </div>
      </section>

      {err && (
        <div className="callout" data-tone="error" role="alert" style={{ marginBottom: 'var(--s-4)' }}>
          <AlertTriangle /> {err}
        </div>
      )}
      <div className="row" style={{ justifyContent: 'flex-end' }}>
        <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
          {t('action.save')}
        </button>
      </div>
    </form>
  )
}
