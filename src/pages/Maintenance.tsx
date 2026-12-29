import { AlertTriangle, CalendarClock, Plus, Trash2 } from 'lucide-react'
import { useState, type FormEvent } from 'react'
import { api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Maintenance as Window, Monitor } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Skeleton, StatusDot } from '../components/ui'
import { MonitorPicker } from './MonitorEditor'
import { notEnded, sameDay, windowErrors } from '../lib/dates'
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
  const { confirm, toast, failed } = useFeedback()
  const windows = useQuery<Window[]>('/maintenance')
  const monitors = useQuery<Monitor[]>('/monitors')
  const creating = query.get('new') === '1'
  const nameOf = (id: number) => monitors.data?.find((m) => m.id === id)?.name ?? `#${id}`

  const cancel = async (w: Window) => {
    const series = w.recurrence !== 'none'
    const ok = await confirm({
      title: t('maint.cancelTitle', { name: w.name }),
      body: series ? t('maint.deleteScheduleBody') : w.active ? t('maint.cancelActiveBody') : t('maint.cancelBody'),
      action: series ? t('maint.deleteSchedule') : t('maint.cancel'),
      danger: true,
    })
    if (!ok) return
    try {
      await api.del(`/maintenance/${w.id}`)
    } catch (err) {
      return failed(err)
    }
    invalidate('/maintenance')
    invalidate('/monitors')
    toast({
      text: t('maint.cancelled', { name: w.name }),
      undo: { action: 'maintenance.delete', target: `maintenance:${w.id}` },
    })
  }

  const startOf = (w: Window) => new Date(w.nextStartsAt ?? w.startsAt).getTime()
  const sorted = (windows.data ?? []).filter((w) => notEnded(w, Date.now())).sort((a, b) => Number(!!b.active) - Number(!!a.active) || startOf(a) - startOf(b))

  const active = sorted.filter((w) => w.active).length
  return (
    <div className="page">
      <PageHeader
        title={t('uptime.maintenance')}
        sub={
          sorted.length > 0 ? (
            <span className="figures">
              <span>{t('maint.fig.windows', { n: sorted.length })}</span>
              {active > 0 && <span>{t('maint.fig.active', { n: active })}</span>}
            </span>
          ) : (
            t('maint.sub')
          )
        }
        actions={
          canManage &&
          !creating && (
            <Link to="/monitors/maintenance?new=1" className="btn btn--primary">
              <Plus /> {t('maint.new')}
            </Link>
          )
        }
      />
      {creating && canManage && <MaintenanceForm monitors={monitors.data ?? []} preselect={Number(query.get('monitor')) || undefined} />}
      {windows.error ? (
        <ErrorState error={windows.error} onRetry={windows.reload} />
      ) : !windows.data ? (
        <div className="stack">
          <Skeleton />
          <Skeleton />
        </div>
      ) : sorted.length === 0 ? (
        <EmptyState icon={<CalendarClock />} title={t('maint.emptyTitle')} body={t('maint.emptyBody')} />
      ) : (
        <>
          <div className="table-wrap">
            <table className="table maint-table">
              <thead>
                <tr>
                  <th>{t('monitors.col.state')}</th>
                  <th>{t('monitors.col.name')}</th>
                  <th>{t('maint.col.when')}</th>
                  <th className="hide-sm">{t('maint.monitors')}</th>
                  <th>
                    <span className="sr-only">{t('monitors.col.actions')}</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {sorted.map((w) => (
                  <tr key={w.id}>
                    <td>
                      <span className="state-cell" data-status={w.active ? 'maintenance' : 'unknown'}>
                        <StatusDot status={w.active ? 'maintenance' : 'pending'} />
                        <span className="state-cell__word">{w.active ? t('maint.state.active') : t('maint.state.scheduled')}</span>
                      </span>
                    </td>
                    <td>
                      <span className="cell-name">{w.name}</span>
                      {w.reason && <span className="cell-reason">{w.reason}</span>}
                    </td>
                    <td className="mono cell-when">
                      {fmt.dateTime(w.nextStartsAt ?? w.startsAt)} → {(sameDay(w.nextStartsAt ?? w.startsAt, w.nextEndsAt ?? w.endsAt) ? fmt.time : fmt.dateTime)(w.nextEndsAt ?? w.endsAt)}
                      {w.recurrence !== 'none' && <span className="faint"> · {t(`maint.rec.${w.recurrence}`)}</span>}
                    </td>
                    <td className="hide-sm">
                      {w.monitorIds.map((id, k) => (
                        <span key={id}>
                          {k > 0 && ', '}
                          <Link to={`/monitors/${id}`}>{nameOf(id)}</Link>
                        </span>
                      ))}
                    </td>
                    <td className="mon-table__menu">
                      {canManage && (
                        <button className="btn btn--sm btn--ghost" onClick={() => cancel(w)} aria-label={w.recurrence !== 'none' ? t('maint.deleteSchedule') : t('maint.cancel')}>
                          <Trash2 /> <span className="hide-md">{w.recurrence !== 'none' ? t('maint.deleteSchedule') : t('maint.cancel')}</span>
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <p className="faint" style={{ fontSize: 'var(--text-xs)', marginTop: 'var(--s-3)' }}>
            {t('maint.sub')}
          </p>
        </>
      )}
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
    const dates = windowErrors(form.startsAt, form.endsAt)
    if (dates.startsAt) errors.startsAt = t('form.required')
    if (dates.endsAt) errors.endsAt = t(dates.endsAt === 'end' ? 'maint.err.end' : 'form.required')
    setErr(errors)
    if (Object.keys(errors).length) return
    setBusy(true)
    try {
      const created = await api.post<Window>('/maintenance', {
        ...form,
        startsAt: new Date(form.startsAt).toISOString(),
        endsAt: new Date(form.endsAt).toISOString(),
      })
      invalidate('/maintenance')
      invalidate('/monitors')
      toast({
        text: t('maint.created', { name: form.name }),
        undo: { action: 'maintenance.create', target: `maintenance:${created.id}` },
      })
      navigate('/monitors/maintenance')
    } catch {
      setErr({ form: t('error.generic.title') })
    } finally {
      setBusy(false)
    }
  }

  return (
    <form className="panel" style={{ marginBottom: 'var(--s-6)', maxWidth: 880 }} onSubmit={submit} noValidate>
      <div className="panel__header">
        <h2 className="panel__title">{t('maint.new')}</h2>
      </div>
      <div className="panel__body stack">
        <div className="form-grid">
          <Field label={t('form.name')} error={err.name}>
            {(id, d) => (
              <input
                id={id}
                aria-describedby={d}
                className="input"
                value={form.name}
                onChange={(e) => setForm({ ...form, name: e.target.value })}
                aria-invalid={!!err.name}
                autoFocus
              />
            )}
          </Field>
          <Field label={t('maint.recurrence')}>
            {(id) => (
              <select
                id={id}
                className="select"
                value={form.recurrence}
                onChange={(e) =>
                  setForm({
                    ...form,
                    recurrence: e.target.value as Window['recurrence'],
                  })
                }
              >
                <option value="none">{t('maint.rec.none')}</option>
                <option value="daily">{t('maint.rec.daily')}</option>
                <option value="weekly">{t('maint.rec.weekly')}</option>
              </select>
            )}
          </Field>
          <Field label={t('maint.start')} error={err.startsAt}>
            {(id, d) => (
              <input
                id={id}
                aria-describedby={d}
                aria-invalid={!!err.startsAt}
                type="datetime-local"
                className="input num"
                value={form.startsAt}
                onChange={(e) => setForm({ ...form, startsAt: e.target.value })}
              />
            )}
          </Field>
          <Field label={t('maint.end')} error={err.endsAt}>
            {(id, d) => (
              <input
                id={id}
                aria-describedby={d}
                type="datetime-local"
                className="input num"
                value={form.endsAt}
                onChange={(e) => setForm({ ...form, endsAt: e.target.value })}
                aria-invalid={!!err.endsAt}
              />
            )}
          </Field>
          <Field label={t('maint.reason')} className="span-2" hint={t('maint.reasonHint')}>
            {(id, d) => (
              <input id={id} aria-describedby={d} className="input" value={form.reason} onChange={(e) => setForm({ ...form, reason: e.target.value })} />
            )}
          </Field>
        </div>
        <div className="field">
          <span className="field__label">{t('maint.monitors')}</span>
          <MonitorPicker label={t('maint.monitors')} others={monitors} value={form.monitorIds} onChange={(v) => setForm({ ...form, monitorIds: v })} />
          {err.monitors && <span className="field__error">{err.monitors}</span>}
        </div>
        {err.form && (
          <div className="callout" data-tone="error" role="alert">
            <AlertTriangle /> {err.form}
          </div>
        )}
      </div>
      <div className="panel__foot row" style={{ justifyContent: 'flex-end' }}>
        <Link to="/monitors/maintenance" className="btn btn--ghost">
          {t('action.cancel')}
        </Link>
        <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
          {t('maint.schedule')}
        </button>
      </div>
    </form>
  )
}
