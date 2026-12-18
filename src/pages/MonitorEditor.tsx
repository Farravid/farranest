import { AlertTriangle, ArrowLeft } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { api } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Monitor, MonitorInput, MonitorType, Service } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Forbidden, PageHeader, Skeleton, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'

const TYPES: MonitorType[] = ['http', 'tcp', 'ping', 'dns', 'docker', 'tls', 'push']

const blank: MonitorInput = {
  name: '',
  type: 'http',
  target: 'https://',
  interval: 60,
  timeout: 10,
  retries: 3,
  retryInterval: 15,
  expectedStatus: '200-299',
  degradedCodes: [429, 503],
  keyword: '',
  keywordMode: 'present',
  jsonPath: '',
  jsonExpected: '',
  dnsRecordType: 'A',
  dnsServer: '',
  dnsExpected: '',
  tlsWarnDays: 14,
  grace: 300,
  ignoreTls: false,
  allowLoginPage: false,
  parentIds: [],
  serviceId: null,
  paused: false,
  notify: true,
  tags: [],
}

export function MonitorEditor({ id, query }: { id?: number; query: URLSearchParams }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const existing = useQuery<Monitor>(id ? `/monitors/${id}` : null)
  const monitors = useQuery<Monitor[]>('/monitors')
  const services = useQuery<Service[]>('/services')
  const [form, setForm] = useState<MonitorInput | null>(id ? null : blank)
  const [err, setErr] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    if (existing.data && !form) setForm({ ...blank, ...existing.data })
  }, [existing.data, form])

  useEffect(() => {
    const sid = query.get('service')
    const svc = services.data?.find((s) => s.id === Number(sid))
    if (!id && svc) setForm((f) => f && { ...f, name: svc.name, target: svc.url, serviceId: svc.id })
  }, [services.data, query, id])

  if (!isAdmin) return <div className="page"><Forbidden /></div>
  const back = (
    <Link to={id ? `/uptime/${id}` : '/uptime'} className="back-link">
      <ArrowLeft /> {id ? existing.data?.name ?? '…' : t('nav.uptime')}
    </Link>
  )
  if (existing.error) return <div className="page">{back}<ErrorState error={existing.error} onRetry={existing.reload} /></div>
  if (!form)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton w={260} h={28} />
        <div style={{ height: 24 }} />
        <Skeleton h={320} r={14} />
      </div>
    )

  const set = <K extends keyof MonitorInput>(k: K, v: MonitorInput[K]) => setForm((f) => f && { ...f, [k]: v })
  const changeType = (type: MonitorType) =>
    setForm((f) => f && { ...f, type, target: f.type === type ? f.target : type === 'http' ? 'https://' : '', retries: type === 'push' ? 1 : f.retries })

  const validate = () => {
    const e: Record<string, string> = {}
    if (!form.name.trim()) e.name = t('form.required')
    if (form.type === 'http') {
      try {
        new URL(form.target)
      } catch {
        e.target = t('form.invalidUrl')
      }
      if (!/^\d{3}(-\d{3})?(,\s*\d{3}(-\d{3})?)*$/.test(form.expectedStatus)) e.expectedStatus = t('monitor.err.status')
    } else if (form.type === 'tcp' || form.type === 'tls') {
      if (!/^[^\s:]+:\d{1,5}$/.test(form.target)) e.target = t('monitor.err.hostPort')
    } else if (form.type !== 'push' && !form.target.trim()) e.target = t('form.required')
    if (form.interval < 20) e.interval = t('monitor.err.interval')
    if (form.retries < 1 || form.retries > 10) e.retries = t('monitor.err.retries')
    return e
  }

  const submit = async (ev: FormEvent) => {
    ev.preventDefault()
    const e = validate()
    setErr(e)
    if (Object.keys(e).length) {
      document.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus()
      return
    }
    setBusy(true)
    try {
      const saved = id ? await api.patch<Monitor>(`/monitors/${id}`, form) : await api.post<Monitor>('/monitors', form)
      invalidate('/monitors')
      invalidate('/services')
      invalidate('/uptime')
      toast({ text: id ? t('monitor.saved', { name: form.name }) : t('monitor.created', { name: form.name }), undo: { action: id ? 'monitor.update' : 'monitor.create', target: form.name } })
      navigate(`/uptime/${saved.id}`)
    } catch {
      setErr({ form: t('error.generic.title') })
    } finally {
      setBusy(false)
    }
  }

  const targetLabel: Record<MonitorType, Key> = {
    http: 'monitor.target.http',
    tcp: 'monitor.target.tcp',
    ping: 'monitor.target.ping',
    dns: 'monitor.target.dns',
    docker: 'monitor.target.docker',
    tls: 'monitor.target.tls',
    push: 'monitor.target.http',
  }
  const others = (monitors.data ?? []).filter((m) => m.id !== id)

  return (
    <div className="page" style={{ maxWidth: 880 }}>
      <PageHeader back={back} title={id ? t('monitor.editTitle') : t('uptime.new')} sub={t('monitor.editorSub')} />
      <form onSubmit={submit} noValidate className="stack" style={{ gap: 'var(--s-6)' }}>
        <section className="panel">
          <div className="panel__header">
            <h2 className="panel__title">{t('monitor.sec.what')}</h2>
          </div>
          <div className="panel__body stack">
            <div className="field">
              <span className="field__label" id="type-label">
                {t('monitor.f.type')}
              </span>
              <div className="segmented" role="radiogroup" aria-labelledby="type-label" style={{ flexWrap: 'wrap' }}>
                {TYPES.map((ty) => (
                  <button type="button" key={ty} role="radio" aria-checked={form.type === ty} onClick={() => changeType(ty)}>
                    {t(`type.${ty}` as Key)}
                  </button>
                ))}
              </div>
              <span className="field__hint">{t(`type.${form.type}.hint` as Key)}</span>
            </div>
            <div className="form-grid">
              <Field label={t('form.name')} error={err.name}>
                {(fid, d) => <input id={fid} aria-describedby={d} className="input" value={form.name} onChange={(e) => set('name', e.target.value)} aria-invalid={!!err.name} />}
              </Field>
              <Field label={t('monitor.f.service')} hint={t('monitor.f.serviceHint')}>
                {(fid) => (
                  <select id={fid} className="select" value={form.serviceId ?? ''} onChange={(e) => set('serviceId', e.target.value ? Number(e.target.value) : null)}>
                    <option value="">{t('common.none')}</option>
                    {services.data?.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                )}
              </Field>
              {form.type !== 'push' && (
                <Field label={t(targetLabel[form.type])} error={err.target} className="span-2">
                  {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={form.target} onChange={(e) => set('target', e.target.value)} aria-invalid={!!err.target} />}
                </Field>
              )}
              {form.type === 'push' && (
                <Field label={t('monitor.f.grace')} hint={t('monitor.f.graceHint')}>
                  {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={0} className="input num" value={form.grace ?? 300} onChange={(e) => set('grace', Number(e.target.value))} />}
                </Field>
              )}
              {form.type === 'push' && (
                <div className="callout span-2">
                  <AlertTriangle />
                  <span>{t('monitor.pushCreateHint')}</span>
                </div>
              )}
            </div>
          </div>
        </section>

        {form.type === 'http' && (
          <section className="panel">
            <div className="panel__header">
              <h2 className="panel__title">{t('monitor.sec.correct')}</h2>
            </div>
            <div className="panel__body stack">
              <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
                {t('monitor.sec.correctHint')}
              </p>
              <div className="form-grid">
                <Field label={t('monitor.f.expected')} error={err.expectedStatus} hint={t('monitor.f.expectedHint')}>
                  {(fid, d) => <input id={fid} aria-describedby={d} className="input num" value={form.expectedStatus} onChange={(e) => set('expectedStatus', e.target.value)} aria-invalid={!!err.expectedStatus} />}
                </Field>
                <Field label={t('monitor.f.degraded')} hint={t('monitor.f.degradedHint')}>
                  {(fid, d) => (
                    <input
                      id={fid}
                      aria-describedby={d}
                      className="input num"
                      value={form.degradedCodes.join(', ')}
                      onChange={(e) => set('degradedCodes', e.target.value.split(/[,\s]+/).map(Number).filter((n) => n >= 100 && n < 600))}
                    />
                  )}
                </Field>
                <Field label={t('monitor.f.keyword')} hint={t('monitor.f.keywordHint')}>
                  {(fid, d) => <input id={fid} aria-describedby={d} className="input" value={form.keyword ?? ''} onChange={(e) => set('keyword', e.target.value)} />}
                </Field>
                <Field label={t('monitor.f.keywordMode')}>
                  {(fid) => (
                    <select id={fid} className="select" value={form.keywordMode} onChange={(e) => set('keywordMode', e.target.value as 'present' | 'absent')}>
                      <option value="present">{t('monitor.f.keywordPresent')}</option>
                      <option value="absent">{t('monitor.f.keywordAbsentOpt')}</option>
                    </select>
                  )}
                </Field>
                <Field label={t('monitor.f.jsonPath')} hint="$.status">
                  {(fid) => <input id={fid} className="input mono" value={form.jsonPath ?? ''} onChange={(e) => set('jsonPath', e.target.value)} />}
                </Field>
                <Field label={t('monitor.f.jsonExpected')} hint="ok">
                  {(fid) => <input id={fid} className="input mono" value={form.jsonExpected ?? ''} onChange={(e) => set('jsonExpected', e.target.value)} />}
                </Field>
                <label className="row span-2" style={{ gap: 10, alignItems: 'flex-start' }}>
                  <input type="checkbox" checked={!!form.allowLoginPage} onChange={(e) => set('allowLoginPage', e.target.checked)} style={{ marginTop: 3 }} />
                  <span>
                    {t('monitor.f.allowLogin')}
                    <span className="field__hint" style={{ display: 'block' }}>{t('monitor.f.allowLoginHint')}</span>
                  </span>
                </label>
                <label className="row span-2" style={{ gap: 10, alignItems: 'flex-start' }}>
                  <input type="checkbox" checked={!!form.ignoreTls} onChange={(e) => set('ignoreTls', e.target.checked)} style={{ marginTop: 3 }} />
                  <span>
                    {t('monitor.f.ignoreTls')}
                    <span className="field__hint" style={{ display: 'block' }}>{t('monitor.f.ignoreTlsHint')}</span>
                  </span>
                </label>
              </div>
            </div>
          </section>
        )}

        {form.type === 'dns' && (
          <section className="panel">
            <div className="panel__body form-grid">
              <Field label={t('monitor.f.dnsType')}>
                {(fid) => (
                  <select id={fid} className="select" value={form.dnsRecordType} onChange={(e) => set('dnsRecordType', e.target.value)}>
                    {['A', 'AAAA', 'CNAME', 'MX', 'TXT', 'NS'].map((r) => (
                      <option key={r}>{r}</option>
                    ))}
                  </select>
                )}
              </Field>
              <Field label={t('monitor.f.dnsServer')} hint={t('monitor.f.dnsServerHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={form.dnsServer ?? ''} onChange={(e) => set('dnsServer', e.target.value)} placeholder="192.168.1.2" />}
              </Field>
              <Field label={t('monitor.f.dnsExpected')} className="span-2">
                {(fid) => <input id={fid} className="input mono" value={form.dnsExpected ?? ''} onChange={(e) => set('dnsExpected', e.target.value)} placeholder="192.168.1.10" />}
              </Field>
            </div>
          </section>
        )}

        {form.type === 'tls' && (
          <section className="panel">
            <div className="panel__body form-grid">
              <Field label={t('monitor.f.tlsWarn')} hint={t('monitor.f.tlsWarnHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={1} className="input num" value={form.tlsWarnDays} onChange={(e) => set('tlsWarnDays', Number(e.target.value))} />}
              </Field>
            </div>
          </section>
        )}

        <section className="panel">
          <div className="panel__header">
            <h2 className="panel__title">{t('monitor.sec.when')}</h2>
          </div>
          <div className="panel__body stack">
            <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
              {t('monitor.sec.whenHint')}
            </p>
            <div className="form-grid">
              <Field label={form.type === 'push' ? t('monitor.f.pushEvery') : t('monitor.f.interval')} error={err.interval} hint={t('unit.secondsHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={20} className="input num" value={form.interval} onChange={(e) => set('interval', Number(e.target.value))} aria-invalid={!!err.interval} />}
              </Field>
              <Field label={t('monitor.f.timeout')} hint={t('unit.secondsHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={1} className="input num" value={form.timeout} onChange={(e) => set('timeout', Number(e.target.value))} />}
              </Field>
              <Field label={t('monitor.f.retries')} error={err.retries} hint={t('monitor.f.retriesHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={1} max={10} className="input num" value={form.retries} onChange={(e) => set('retries', Number(e.target.value))} aria-invalid={!!err.retries} />}
              </Field>
              <Field label={t('monitor.f.retryInterval')} hint={t('monitor.f.retryIntervalHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={5} className="input num" value={form.retryInterval} onChange={(e) => set('retryInterval', Number(e.target.value))} />}
              </Field>
            </div>
            <div className="callout">
              <AlertTriangle />
              <span>{t('monitor.confirmSummary', { n: form.retries, s: form.retryInterval, total: form.retryInterval * (2 ** Math.max(0, form.retries - 1) - 1) || form.retryInterval })}</span>
            </div>
          </div>
        </section>

        <section className="panel">
          <div className="panel__header">
            <h2 className="panel__title">{t('monitor.sec.deps')}</h2>
          </div>
          <div className="panel__body stack">
            <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
              {t('monitor.sec.depsHint')}
            </p>
            {others.length === 0 ? (
              <p className="faint">{t('monitor.noOthers')}</p>
            ) : (
              <div className="form-grid">
                {others.map((o) => (
                  <label key={o.id} className="row" style={{ gap: 10 }}>
                    <input
                      type="checkbox"
                      checked={form.parentIds.includes(o.id)}
                      onChange={(e) => set('parentIds', e.target.checked ? [...form.parentIds, o.id] : form.parentIds.filter((x) => x !== o.id))}
                    />
                    <span className="truncate">{o.name}</span>
                  </label>
                ))}
              </div>
            )}
          </div>
          <hr className="divider" />
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('monitor.f.notify')}</strong>
              <span>{t('monitor.f.notifyHint')}</span>
            </div>
            <Switch checked={form.notify} onChange={(v) => set('notify', v)} label={t('monitor.f.notify')} />
          </div>
        </section>

        {err.form && (
          <div className="callout" data-tone="error" role="alert">
            <AlertTriangle />
            {err.form}
          </div>
        )}
        <div className="row" style={{ justifyContent: 'flex-end' }}>
          <Link to={id ? `/uptime/${id}` : '/uptime'} className="btn btn--ghost">
            {t('action.cancel')}
          </Link>
          <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
            {id ? t('action.save') : t('monitor.create')}
          </button>
        </div>
      </form>
    </div>
  )
}
