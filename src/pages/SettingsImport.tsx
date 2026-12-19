import { AlertTriangle, FileUp, Upload } from 'lucide-react'
import { useState, type ChangeEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate } from '../api/store'
import type { KumaItem, KumaNote, KumaReport } from '../api/types'
import { Forbidden } from '../components/ui'
import { useI18n, type Key, type T } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { Block, Row, SectionHead } from './settingsKit'

// Settings › Import: Uptime Kuma 2.x. The file is sent twice, once for the preview and once to apply,
// so the server never keeps an upload between requests.

const PREVIEW = '/import/uptime-kuma/preview'
const APPLY = '/import/uptime-kuma'
const ERRORS = ['no_file', 'too_large', 'not_kuma', 'kuma_too_old']

const errText = (err: unknown, t: T) => {
  if (err instanceof ApiError && ERRORS.includes(err.code)) return t(`import.error.${err.code}` as Key)
  return err instanceof ApiError && err.message && err.message !== err.code ? err.message : t('error.generic.title')
}

// Codes the UI doesn't know yet (a newer server) fall back to the raw code rather than a missing key.
const say = (t: T, prefix: 'import.reason' | 'import.note', code: string, value?: string) => {
  const key = `${prefix}.${code}` as Key
  const s = t(key, value === undefined ? undefined : { value })
  return s === key ? (value ? `${code}: ${value}` : code) : s
}

const creates = (items: KumaItem[]) => items.filter((i) => i.action === 'create').length

export function ImportSection() {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const [file, setFile] = useState<File | null>(null)
  const [report, setReport] = useState<KumaReport | null>(null)
  const [busy, setBusy] = useState<'' | 'preview' | 'apply'>('')
  const [err, setErr] = useState('')
  if (!isAdmin) return <Forbidden />

  const send = async (path: string, f: File) => {
    const form = new FormData()
    form.append('file', f)
    return api.upload<KumaReport>(path, form)
  }

  const choose = async (e: ChangeEvent<HTMLInputElement>) => {
    const f = e.target.files?.[0]
    e.target.value = ''
    if (!f) return
    setFile(f)
    setReport(null)
    setErr('')
    setBusy('preview')
    try {
      setReport(await send(PREVIEW, f))
    } catch (er) {
      setErr(errText(er, t))
    } finally {
      setBusy('')
    }
  }

  const apply = async () => {
    if (!file) return
    setErr('')
    setBusy('apply')
    try {
      setReport(await send(APPLY, file))
      invalidate('/monitors')
      invalidate('/maintenance')
      invalidate('/settings')
      invalidate('/audit')
    } catch (er) {
      setErr(errText(er, t))
    } finally {
      setBusy('')
    }
  }

  const counts = report && { monitors: creates(report.monitors), channels: creates(report.notifications), windows: creates(report.maintenance) }
  const nothing = counts && counts.monitors + counts.channels + counts.windows === 0

  return (
    <>
      <SectionHead title={t('settings.import')} intro={t('import.intro')} />

      <Block title={t('import.kuma.title')} hint={t('import.kuma.hint')}>
        <div className="set-block__body stack import-intro">
          <p>{t('import.kuma.what')}</p>
          <p>{t('import.kuma.channels')}</p>
          <p>{t('import.kuma.where')}</p>
        </div>
        <Row label={t('import.kuma.file')} hint={file ? t('import.kuma.chosen', { name: file.name }) : t('import.kuma.fileHint')}>
          <label className="btn import-file" aria-disabled={busy !== '' || undefined}>
            <FileUp /> {t('import.kuma.choose')}
            <input type="file" className="sr-only" accept=".db,.sqlite,application/vnd.sqlite3,application/x-sqlite3" disabled={busy !== ''} onChange={choose} />
          </label>
        </Row>
      </Block>

      <div aria-live="polite">
        {busy === 'preview' && <p className="set-empty set-gap">{t('import.kuma.reading')}</p>}
        {err && (
          <div className="callout set-gap" data-tone="error" role="alert">
            <AlertTriangle />
            <span>{err}</span>
          </div>
        )}
        {report?.applied && counts && (
          <div className="callout set-gap">
            <Upload />
            <span>
              <strong>{t('import.result.title')}</strong> · {t('import.result.summary', counts)}
            </span>
          </div>
        )}
      </div>

      {report && counts && (
        <>
          {!report.applied && <h3 className="import-title">{t('import.preview.title')}</h3>}
          <Group title={t('import.group.monitors')} items={report.monitors} applied={report.applied} link={(id) => `/monitors/${id}`} target />
          <Group title={t('import.group.notifications')} items={report.notifications} applied={report.applied} link={() => '/settings/alerts'} />
          <Group title={t('import.group.maintenance')} items={report.maintenance} applied={report.applied} link={() => '/monitors/maintenance'} />
          {!report.applied && (
            <div className="set-save" data-dirty={nothing ? undefined : ''}>
              <span className="set-save__state">{nothing ? t('import.preview.none') : ''}</span>
              <button type="button" className="btn btn--primary" disabled={busy !== '' || !!nothing} aria-busy={busy === 'apply'} onClick={apply}>
                {busy === 'apply' ? t('import.importing') : t('import.confirm', counts)}
              </button>
            </div>
          )}
        </>
      )}
    </>
  )
}

function Group({ title, items, applied, link, target }: { title: string; items: KumaItem[]; applied: boolean; link: (id: number | string) => string; target?: boolean }) {
  const { t } = useI18n()
  if (!items.length) return null
  const made = creates(items)
  const hint = t(applied ? 'import.countsDone' : 'import.counts', { create: made, skip: items.length - made })
  return (
    <Block title={title} hint={hint}>
      <div className="table-wrap set-table">
        <table className="table table--compact">
          <thead>
            <tr>
              <th>{t('import.col.name')}</th>
              <th>{t('import.col.kind')}</th>
              {target && <th>{t('import.col.target')}</th>}
              <th>{t('import.col.result')}</th>
            </tr>
          </thead>
          <tbody>
            {items.map((it) => (
              <tr key={it.kumaId}>
                <td>
                  {applied && it.id !== undefined ? (
                    <Link to={link(it.id)} className="cell-name">
                      {it.name}
                    </Link>
                  ) : (
                    <span className="cell-name">{it.name}</span>
                  )}
                </td>
                <td className="mono">
                  {it.kind}
                  {it.as && <span className="faint"> → {it.as}</span>}
                </td>
                {target && <td className="mono truncate cell-target" title={it.target}>{it.target}</td>}
                <td>
                  {it.action === 'create' ? (
                    <span className="badge badge--accent">{t(applied ? 'import.created' : 'import.create')}</span>
                  ) : (
                    <span className="badge">{t('import.skip')}</span>
                  )}
                  {it.reason && <span className="cell-reason">{say(t, 'import.reason', it.reason)}</span>}
                  <Notes notes={it.notes} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Block>
  )
}

function Notes({ notes }: { notes: KumaNote[] }) {
  const { t } = useI18n()
  return (
    <>
      {notes.map((n, i) => (
        <span key={i} className="cell-reason">
          {say(t, 'import.note', n.code, n.value)}
        </span>
      ))}
    </>
  )
}
