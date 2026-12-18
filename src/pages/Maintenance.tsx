import { AlertTriangle, ArrowLeft, CalendarClock, Plus, Trash2 } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Maintenance as Window, Monitor } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Skeleton, StatusBadge } from '../components/ui'
import { useI18n } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'

function localInput(d: Date) {
  const off = d.getTimezoneOffset() * 60000
  return new Date(d.getTime() - off).toISOString().slice(0, 16)
}

export function Maintenance({ query }: { query: URLSearchParams }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  // Opening a window is how an agent with `restart` silences a service it is about to restart.
  const canManage = isAdmin || can('restart')
  const { confirm, toast } = useFeedback()
  const windows = useQuery<Window[]>('/maintenance')
  const monitors = useQuery<Monitor[]>('/monitors')
  const creating = query.get('new') === '1'
  const nameOf = (id: number) => monitors.data?.find((m) => m.id === id)?.name ?? `#${id}`

  const cancel = async (w: Window) => {
    const ok = await confirm({ title: t('maint.cancelTitle', { name: w.name }), body: w.active ? t('maint.cancelActiveBody') : t('maint.cancelBody'), action: t('maint.cancel'), danger: true })
    if (!ok) return
    await api.del(`/maintenance/${w.id}`)
    invalidate('/maintenance')
    invalidate('/monitors')
    toast({ text: t('maint.cancelled', { name: w.name }), undo: { action: 'maintenance.delete', target: w.name } })
  }

  const sorted = [...(windows.data ?? [])].sort((a, b) => Number(!!b.active) - Number(!!a.active) || a.startsAt.localeCompare(b.startsAt))

  return (
    <div className="page" style={{ maxWidth: 960 }}>
      <PageHeader
        back={
          <Link to="/uptime" className="back-link">
            <ArrowLeft /> {t('nav.uptime')}
          </Link>
        }
        title={t('uptime.maintenance')}
        sub={t('maint.sub')}
        actions={
          canManage &&
          !creating && (
            <Link to="/uptime/maintenance?new=1" className="btn btn--primary">
              <Plus /> {t('maint.new')}
            </Link>
          )
        }
      />
      {creating && canManage && <MaintenanceForm monitors={monitors.data ?? []} preselect={Number(query.get('monitor')) || undefined} />}
      <section className="panel">
        {windows.error ? (
          <ErrorState error={windows.error} onRetry={windows.reload} />
        ) : !windows.data ? (
          <div className="panel__body stack">
            <Skeleton />
            <Skeleton />
          </div>
        ) : sorted.length === 0 ? (
          <EmptyState icon={<CalendarClock />} title={t('maint.emptyTitle')} body={t('maint.emptyBody')} />
        ) : (
          <ul className="events">
            {sorted.map((w) => (
              <li key={w.id} style={{ gridTemplateColumns: 'minmax(0,1fr) auto' }}>
                <div style={{ minWidth: 0 }}>
                  <div className="row" style={{ flexWrap: 'wrap' }}>
                    <strong style={{ fontWeight: 500 }}>{w.name}</strong>
                    {w.active && <StatusBadge status="maintenance" />}
                    {w.recurrence !== 'none' && <span className="badge">{t(`maint.rec.${w.recurrence}`)}</span>}
                  </div>
                  <div className="muted">
                    {fmt.dateTime(w.startsAt)} → {fmt.time(w.endsAt)} · {w.monitorIds.map(nameOf).join(', ')}
                  </div>
                  {w.reason && <div className="faint">{w.reason}</div>}
                </div>
                {canManage && (
                  <button className="btn btn--sm btn--ghost" onClick={() => cancel(w)}>
                    <Trash2 /> {t('maint.cancel')}
                  </button>
                )}
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  )
}

function MaintenanceForm({ monitors, preselect }: { monitors: Monitor[]; preselect?: number }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const start = new Date(Date.now() + 5 * 60000)
  const [form, setForm] = useState({
    name: '',
    monitorIds: preselect ? [preselect] : ([] as number[]),
    startsAt: localInput(start),
    endsAt: localInput(new Date(start.getTime() + 60 * 60000)),
    recurrence: 'none' as Window['recurrence'],
    reason: '',
  })
  const [err, setErr] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const errors: Record<string, string> = {}
    if (!form.name.trim()) errors.name = t('form.required')
    if (!form.monitorIds.length) errors.monitors = t('maint.err.monitors')
    if (new Date(form.endsAt) <= new Date(form.startsAt)) errors.endsAt = t('maint.err.end')
    setErr(errors)
    if (Object.keys(errors).length) return
    setBusy(true)
    try {
      await api.post('/maintenance', { ...form, startsAt: new Date(form.startsAt).toISOString(), endsAt: new Date(form.endsAt).toISOString() })
      invalidate('/maintenance')
      invalidate('/monitors')
      toast({ text: t('maint.created', { name: form.name }), undo: { action: 'maintenance.create', target: form.name } })
      navigate('/uptime/maintenance')
    } catch {
      setErr({ form: t('error.generic.title') })
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="panel" style={{ marginBottom: 'var(--s-6)' }} onSubmit={submit} noValidate>
      <div className="panel__header">
        <h2 className="panel__title">{t('maint.new')}</h2>
      </div>
      <div className="panel__body stack">
        <div className="form-grid">
          <Field label={t('form.name')} error={err.name}>
            {(id, d) => <input id={id} aria-describedby={d} className="input" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} aria-invalid={!!err.name} autoFocus />}
          </Field>
          <Field label={t('maint.recurrence')}>
            {(id) => (
              <select id={id} className="select" value={form.recurrence} onChange={(e) => setForm({ ...form, recurrence: e.target.value as Window['recurrence'] })}>
                <option value="none">{t('maint.rec.none')}</option>
                <option value="daily">{t('maint.rec.daily')}</option>
                <option value="weekly">{t('maint.rec.weekly')}</option>
              </select>
            )}
          </Field>
          <Field label={t('maint.start')}>
            {(id) => <input id={id} type="datetime-local" className="input num" value={form.startsAt} onChange={(e) => setForm({ ...form, startsAt: e.target.value })} />}
          </Field>
          <Field label={t('maint.end')} error={err.endsAt}>
            {(id, d) => <input id={id} aria-describedby={d} type="datetime-local" className="input num" value={form.endsAt} onChange={(e) => setForm({ ...form, endsAt: e.target.value })} aria-invalid={!!err.endsAt} />}
          </Field>
          <Field label={t('maint.reason')} className="span-2" hint={t('maint.reasonHint')}>
            {(id, d) => <input id={id} aria-describedby={d} className="input" value={form.reason} onChange={(e) => setForm({ ...form, reason: e.target.value })} />}
          </Field>
        </div>
        <fieldset className="field" style={{ border: 0, padding: 0, margin: 0 }}>
          <legend className="field__label" style={{ marginBottom: 6 }}>
            {t('maint.monitors')}
          </legend>
          <div className="form-grid">
            {monitors.map((m) => (
              <label key={m.id} className="row" style={{ gap: 10 }}>
                <input
                  type="checkbox"
                  checked={form.monitorIds.includes(m.id)}
                  onChange={(e) => setForm({ ...form, monitorIds: e.target.checked ? [...form.monitorIds, m.id] : form.monitorIds.filter((x) => x !== m.id) })}
                />
                <span className="truncate">{m.name}</span>
              </label>
            ))}
          </div>
          {err.monitors && <span className="field__error">{err.monitors}</span>}
        </fieldset>
        {err.form && (
          <div className="callout" data-tone="error" role="alert">
            <AlertTriangle /> {err.form}
          </div>
        )}
      </div>
      <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
        <Link to="/uptime/maintenance" className="btn btn--ghost">
          {t('action.cancel')}
        </Link>
        <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
          {t('maint.schedule')}
        </button>
      </div>
    </form>
  )
}
