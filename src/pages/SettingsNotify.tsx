import { useEffect, useState } from 'react'
import { api, ApiError } from '../api/client'
import type { NotifyRoute, Severity } from '../api/types'
import { Field } from '../components/ui'
import { useI18n } from '../i18n'

// Pieces of Settings › Notifications shared by every channel: what it receives and how its messages read.

/** Lowest severity a channel receives. */
export function SeveritySelect({ id, value, onChange, describedBy }: { id?: string; value?: Severity | ''; onChange: (v: Severity | '') => void; describedBy?: string }) {
  const { t } = useI18n()
  return (
    <select id={id} aria-describedby={describedBy} aria-label={id ? undefined : t('notif.minSeverity')} className="select" value={value || ''} onChange={(e) => onChange(e.target.value as Severity | '')}>
      <option value="">{t('notif.sevAll')}</option>
      <option value="warning">{t('notif.sevWarning')}</option>
      <option value="critical">{t('notif.sevCritical')}</option>
    </select>
  )
}

/** Title and body templates of one channel, with a preview over a sample outage. */
export function MessageEditor({ channel, route, onChange }: { channel: 'ntfy' | 'shoutrrr'; route: NotifyRoute; onChange: (r: Partial<NotifyRoute>) => void }) {
  const { t } = useI18n()
  const title = route.titleTemplate ?? ''
  const body = route.bodyTemplate ?? ''
  const [preview, setPreview] = useState<{ title: string; body: string } | null>(null)
  const [error, setError] = useState('')
  useEffect(() => {
    let live = true
    const timer = setTimeout(async () => {
      try {
        const p = await api.post<{ title: string; body: string }>('/settings/notifications/preview', { channel, titleTemplate: title, bodyTemplate: body })
        if (live) {
          setPreview(p)
          setError('')
        }
      } catch (er) {
        if (live) setError(er instanceof ApiError ? er.message : String(er))
      }
    }, 300)
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [channel, title, body])
  return (
    <div className="msg-editor">
      <div className="msg-editor__fields">
        <Field label={t('notif.titleTemplate')}>
          {(id) => <input id={id} className="input mono" placeholder="{{.Title}}" value={title} onChange={(e) => onChange({ titleTemplate: e.target.value })} />}
        </Field>
        <Field label={t('notif.bodyTemplate')} hint={t('notif.templateVars')} error={error || undefined}>
          {(id, h) => <textarea id={id} aria-describedby={h} className="input mono" rows={4} placeholder={channel === 'shoutrrr' ? '{{.Message}}\n{{.URL}}' : '{{.Message}}'} value={body} onChange={(e) => onChange({ bodyTemplate: e.target.value })} />}
        </Field>
      </div>
      <figure className="msg-preview" aria-live="polite">
        <figcaption>{t('notif.preview')}</figcaption>
        {preview ? (
          <>
            <strong>{preview.title}</strong>
            <p>{preview.body}</p>
          </>
        ) : (
          <p className="muted">…</p>
        )}
      </figure>
    </div>
  )
}
