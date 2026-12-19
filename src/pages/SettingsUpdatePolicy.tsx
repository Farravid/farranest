import { AlertTriangle, Plus, Trash2 } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { GitProvider, UpdateMode, UpdateSettings } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Forbidden, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { useSession } from '../session'
import { Block, FormSkeleton, SaveFoot, SectionHead, UnitInput, same } from './settingsKit'

// Settings › Update policy.
const DAYS = [1, 2, 3, 4, 5, 6, 7]
const HHMM = '([01][0-9]|2[0-3]):[0-5][0-9]'
const hhmm = new RegExp(`^${HHMM}$`)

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
  const head = <SectionHead title={t('settings.updates')} intro={t('updset.intro')} />
  if (!isAdmin) return <Forbidden />
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!d)
    return (
      <>
        {head}
        <FormSkeleton rows={4} />
      </>
    )

  const dirty = !!q.data && !same(d, q.data)
  const save = async (e?: FormEvent) => {
    e?.preventDefault()
    const badWin = d.windows.find((w) => !hhmm.test(w.from) || !hhmm.test(w.to) || w.days.length === 0)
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
  const setGit = (patch: Partial<UpdateSettings['git']>) => setD({ ...d, git: { ...d.git, ...patch } })
  const setNotes = (patch: Partial<UpdateSettings['releaseNotes']>) => setD({ ...d, releaseNotes: { ...d.releaseNotes, ...patch } })

  return (
    <form onSubmit={save} noValidate>
      {head}

      <Block title={t('set.checks')} hint={t('updset.enabledHint')} control={<Switch checked={d.enabled} onChange={(v) => setD({ ...d, enabled: v })} label={t('updset.enabled')} />}>
        <div className="set-block__body form-grid">
          <Field label={t('updset.every')} hint={t('set.everyHint')}>
            {(fid, h) => <UnitInput id={fid} aria-describedby={h} unit={t('set.unitMinutes')} min={30} value={d.checkEveryMinutes} onChange={(e) => setD({ ...d, checkEveryMinutes: Number(e.target.value) })} />}
          </Field>
          <Field label={t('upd.minAge')} hint={t('set.minAgeHint')}>
            {(fid, h) => <UnitInput id={fid} aria-describedby={h} unit={t('set.unitDays')} min={0} max={60} value={d.minAgeDays} onChange={(e) => setD({ ...d, minAgeDays: Number(e.target.value) })} />}
          </Field>
          <Field label={t('upd.verify')} hint={t('updset.verifyHint')}>
            {(fid, h) => <UnitInput id={fid} aria-describedby={h} unit={t('set.unitSeconds')} min={60} value={d.verifySeconds} onChange={(e) => setD({ ...d, verifySeconds: Number(e.target.value) })} />}
          </Field>
          <Field label={t('updset.deploy')} hint={t('updset.deployHint')}>
            {(fid, h) => <UnitInput id={fid} aria-describedby={h} unit={t('set.unitSeconds')} min={60} value={d.deployTimeoutSeconds} onChange={(e) => setD({ ...d, deployTimeoutSeconds: Number(e.target.value) })} />}
          </Field>
        </div>
      </Block>

      <Block
        title={t('updset.windows')}
        hint={t('updset.windowsIntro')}
        control={
          <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, windows: [...d.windows, { days: [1, 2, 3, 4, 5, 6, 7], from: '03:00', to: '06:00' }] })}>
            <Plus /> {t('updset.addWindow')}
          </button>
        }
      >
        {d.windows.length === 0 ? (
          <p className="set-block__body set-empty">{t('updset.noWindows')}</p>
        ) : (
          d.windows.map((w, i) => (
            <div className="setting-row set-window" key={i}>
              <div className="day-picker" role="group" aria-label={t('updset.days')}>
                {DAYS.map((day) => (
                  <button
                    type="button"
                    key={day}
                    aria-pressed={w.days.includes(day)}
                    aria-label={t(`set.day.${day}` as Key)}
                    onClick={() => setWin(i, { days: w.days.includes(day) ? w.days.filter((x) => x !== day) : [...w.days, day].sort() })}
                  >
                    {t(`updset.day.${day}` as Key)}
                  </button>
                ))}
              </div>
              <span className="set-window__time">
                <input className="input num" inputMode="numeric" pattern={HHMM} maxLength={5} placeholder="HH:MM" aria-label={t('updset.from')} value={w.from} onChange={(e) => setWin(i, { from: e.target.value })} />
                <span className="faint">–</span>
                <input className="input num" inputMode="numeric" pattern={HHMM} maxLength={5} placeholder="HH:MM" aria-label={t('updset.to')} value={w.to} onChange={(e) => setWin(i, { to: e.target.value })} />
              </span>
              <button type="button" className="icon-btn" aria-label={t('updset.removeWindow')} onClick={() => setD({ ...d, windows: d.windows.filter((_, k) => k !== i) })}>
                <Trash2 />
              </button>
            </div>
          ))
        )}
      </Block>

      <Block title={t('updset.git')} hint={t('updset.gitIntro')}>
        <div className="set-block__body stack" style={{ gap: 'var(--s-5)' }}>
          <div className="form-grid set-grid-3">
            <Field label={t('updset.provider')}>
              {(fid) => (
                <select id={fid} className="select" value={d.git.provider} onChange={(e) => setGit({ provider: e.target.value as GitProvider, url: '', token: '' })}>
                  <option value="gitea">{t('updset.provider.gitea')}</option>
                  <option value="github">{t('updset.provider.github')}</option>
                </select>
              )}
            </Field>
            <Field label={t('updset.gitUrl')} hint={d.git.provider === 'github' ? t('updset.gitUrlGithubHint') : undefined}>
              {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" placeholder={d.git.provider === 'github' ? 'https://api.github.com' : 'https://git.home.arpa'} value={d.git.url} onChange={(e) => setGit({ url: e.target.value })} />}
            </Field>
            <Field label={t('updset.gitToken')} hint={d.git.hasToken ? t('notif.tokenSaved') : undefined}>
              {(fid, h) => <input id={fid} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={d.git.hasToken ? '••••••••' : ''} title={t('updset.gitTokenHint')} value={d.git.token ?? ''} onChange={(e) => setGit({ token: e.target.value })} />}
            </Field>
          </div>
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
        </div>
        <div className="set-subhead">
          <h4>{t('set.repos')}</h4>
          <button type="button" className="btn btn--sm" onClick={() => setGit({ repos: [...d.git.repos, { repo: '', branch: 'main', hostPath: '', repoPath: '' }] })}>
            <Plus /> {t('updset.addRepo')}
          </button>
        </div>
        {d.git.repos.length === 0 ? (
          <p className="set-block__body set-empty">{t('set.noRepos')}</p>
        ) : (
          <div className="table-wrap set-table">
            <table className="table">
              <thead>
                <tr>
                  <th>
                    {t('updset.repo')} <span className="faint">({t('updset.repoHint')})</span>
                  </th>
                  <th style={{ width: 120 }}>{t('updset.branch')}</th>
                  <th>{t('updset.hostPath')}</th>
                  <th>{t('updset.repoPath')}</th>
                  <th style={{ width: 48 }} aria-label={t('set.actions')} />
                </tr>
              </thead>
              <tbody>
                {d.git.repos.map((r, i) => (
                  <tr key={i}>
                    <td>
                      <input className="input mono" aria-label={t('updset.repo')} placeholder="alex/homelab" value={r.repo} onChange={(e) => setRepo(i, { repo: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.branch')} value={r.branch} onChange={(e) => setRepo(i, { branch: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.hostPath')} placeholder="/srv/stacks" value={r.hostPath} onChange={(e) => setRepo(i, { hostPath: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" aria-label={t('updset.repoPath')} placeholder="stacks" value={r.repoPath} onChange={(e) => setRepo(i, { repoPath: e.target.value })} />
                    </td>
                    <td data-align="end">
                      <button type="button" className="icon-btn" aria-label={t('updset.removeRepo')} onClick={() => setGit({ repos: d.git.repos.filter((_, k) => k !== i) })}>
                        <Trash2 />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Block>

      <Block
        title={t('updset.registries')}
        hint={t('updset.registriesIntro')}
        control={
          <button type="button" className="btn btn--sm" onClick={() => setD({ ...d, registries: [...d.registries, { host: '', username: '', hasPassword: false }] })}>
            <Plus /> {t('updset.addRegistry')}
          </button>
        }
      >
        {d.registries.length === 0 ? (
          <p className="set-block__body set-empty">{t('updset.noRegistries')}</p>
        ) : (
          <div className="table-wrap set-table">
            <table className="table">
              <thead>
                <tr>
                  <th>{t('updset.regHost')}</th>
                  <th>{t('updset.regUser')}</th>
                  <th>{t('updset.regPassword')}</th>
                  <th style={{ width: 48 }} aria-label={t('set.actions')} />
                </tr>
              </thead>
              <tbody>
                {d.registries.map((r, i) => (
                  <tr key={i}>
                    <td>
                      <input className="input mono" aria-label={t('updset.regHost')} placeholder="ghcr.io" value={r.host} onChange={(e) => setReg(i, { host: e.target.value })} />
                    </td>
                    <td>
                      <input className="input" aria-label={t('updset.regUser')} value={r.username} onChange={(e) => setReg(i, { username: e.target.value })} />
                    </td>
                    <td>
                      <input className="input mono" type="password" autoComplete="off" aria-label={t('updset.regPassword')} placeholder={r.hasPassword ? '••••••••' : undefined} value={r.password ?? ''} onChange={(e) => setReg(i, { password: e.target.value })} />
                    </td>
                    <td data-align="end">
                      <button type="button" className="icon-btn" aria-label={t('updset.removeRegistry')} onClick={() => setD({ ...d, registries: d.registries.filter((_, k) => k !== i) })}>
                        <Trash2 />
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Block>

      <Block title={t('updset.github')} hint={t('updset.githubHint')} control={<Switch checked={d.releaseNotes.github} onChange={(v) => setNotes({ github: v })} label={t('updset.github')} />}>
        {d.releaseNotes.github && (
          <div className="set-block__body form-grid">
            <Field label={t('updset.githubToken')} hint={d.releaseNotes.hasGithubToken ? t('notif.tokenSaved') : t('updset.githubTokenHint')}>
              {(fid, h) => (
                <input id={fid} aria-describedby={h} type="password" autoComplete="off" className="input mono" placeholder={d.releaseNotes.hasGithubToken ? '••••••••' : 'github_pat_…'} value={d.releaseNotes.githubToken ?? ''} onChange={(e) => setNotes({ githubToken: e.target.value })} />
              )}
            </Field>
          </div>
        )}
      </Block>

      <Block title={t('updset.inPlace')} hint={t('updset.inPlaceHint')} control={<Switch checked={d.inPlace} onChange={(v) => setD({ ...d, inPlace: v })} label={t('updset.inPlace')} />}>
        {d.inPlace && (
          <div className="set-block__body">
            <div className="callout" data-tone="error">
              <AlertTriangle />
              <span>{t('updset.inPlaceWarn')}</span>
            </div>
          </div>
        )}
      </Block>

      <SaveFoot
        dirty={dirty}
        busy={busy}
        note={
          err ? (
            <span className="set-save__error" role="alert">
              <AlertTriangle /> {err}
            </span>
          ) : undefined
        }
      />
    </form>
  )
}
