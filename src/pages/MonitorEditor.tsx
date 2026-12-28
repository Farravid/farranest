import { AlertTriangle, ArrowLeft, Info, Plus, Search, X } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Machine, Monitor, MonitorInput, MonitorType, Service } from '../api/types'
import { useFeedback } from '../components/feedback'
import { DraftInput, ErrorState, Field, Forbidden, PageHeader, Skeleton, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { alertDelay } from '../lib/alertDelay'
import { parseCodes } from '../lib/lists'
import { Link, navigate } from '../lib/router'
import { checkableFrom, checkFromChoices } from '../lib/checkFrom'
import { methodHasBody, requestPayload, savedSecretHeaders } from '../lib/request'
import { useSession } from '../session'
import { ManagedNote } from './ConfigFile'
import { monitorLabel } from './MonitorList'

const TYPES: MonitorType[] = ['http', 'tcp', 'ping', 'dns', 'docker', 'tls', 'domain', 'push']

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
  checkFrom: 0,
  dnsRecordType: 'A',
  dnsServer: '',
  dnsExpected: '',
  tlsWarnDays: 14,
  domainWarnDays: 30,
  grace: 300,
  ignoreTls: false,
  allowLoginPage: false,
  parentIds: [],
  serviceId: null,
  paused: false,
  notify: true,
  tags: [],
  group: '',
}

export function MonitorEditor({ id, query }: { id?: number; query: URLSearchParams }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const existing = useQuery<Monitor>(id ? `/monitors/${id}` : null)
  const monitors = useQuery<Monitor[]>('/monitors')
  const services = useQuery<Service[]>('/services')
  const machines = useQuery<Machine[]>('/machines')
  const [edited, setForm] = useState<MonitorInput | null>(id ? null : blank)
  const form = edited ?? (existing.data ? { ...blank, ...existing.data } : null)
  const [err, setErr] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  const filled = useRef<number>(undefined)
  useEffect(() => {
    const sid = query.get('service')
    const svc = services.data?.find((s) => s.id === Number(sid))
    if (id || !svc || filled.current === svc.id) return
    filled.current = svc.id
    setForm((f) => f && { ...f, name: svc.name, target: svc.url, serviceId: svc.id })
  }, [services.data, query, id])

  if (!isAdmin) return <div className="page"><Forbidden /></div>
  const back = (
    <Link to={id ? `/monitors/${id}` : '/monitors'} className="back-link">
      <ArrowLeft /> {id ? existing.data?.name ?? '…' : t('nav.monitors')}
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

  const set = <K extends keyof MonitorInput>(k: K, v: MonitorInput[K]) => setForm((f) => ({ ...(f ?? form), [k]: v }))
  const changeType = (type: MonitorType) =>
    setForm({
      ...form,
      type,
      target: form.type === type ? form.target : type === 'http' ? 'https://' : '',
      retries: type === 'push' ? 1 : form.type === 'push' ? blank.retries : form.retries,
      // The registry is asked at most every 12 h, so a shorter interval only repeats the same answer.
      interval: type === 'domain' ? 43200 : form.type === 'domain' ? 60 : form.interval,
    })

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
    } else if (form.type === 'domain') {
      if (!/^[^\s/:]+\.[^\s/:]+$/.test(form.target.trim().replace(/^https?:\/\//, '').replace(/[/:].*$/, ''))) e.target = t('monitor.err.domain')
      if (!form.domainWarnDays || form.domainWarnDays < 1 || form.domainWarnDays > 365) e.domainWarnDays = t('monitor.err.domainWarn')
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
      const body = requestPayload(form)
      const saved = id ? await api.patch<Monitor>(`/monitors/${id}`, body) : await api.post<Monitor>('/monitors', body)
      invalidate('/monitors')
      invalidate('/services')
      invalidate('/uptime')
      toast({ text: id ? t('monitor.saved', { name: form.name }) : t('monitor.created', { name: form.name }), undo: { action: id ? 'monitor.update' : 'monitor.create', target: `monitor:${saved.id}` } })
      navigate(`/monitors/${saved.id}`)
    } catch (e) {
      // 400s carry a plain reason from the server (already in the person's language).
      setErr({ form: e instanceof ApiError && e.status === 400 && e.message ? e.message : t('error.generic.title') })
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
    domain: 'monitor.target.domain',
    push: 'monitor.target.http',
  }
  const moved = !!id && (form.checkFrom ?? 0) !== (existing.data?.checkFrom ?? 0)
  const others = (monitors.data ?? []).filter((m) => m.id !== id)
  const configKey = existing.data?.configKey

  return (
    <div className="page">
      <PageHeader back={back} title={configKey ? t('monitor.viewSettings') : id ? t('monitor.editTitle') : t('uptime.new')} sub={t('monitor.editorSub')} />
      {configKey && <ManagedNote configKey={configKey} />}
      <form onSubmit={submit} noValidate>
      <fieldset className="set-fieldset stack" disabled={!!configKey} style={{ gap: 'var(--s-6)', maxWidth: 880 }}>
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
              {checkableFrom(form.type) && (
                <CheckFromField
                  machines={machines.data}
                  value={form.checkFrom ?? 0}
                  onChange={(v) => set('checkFrom', v)}
                  http={form.type === 'http'}
                  retype={moved && (!!existing.data?.hasAuthSecret || savedSecretHeaders(existing.data?.headers).size > 0)}
                />
              )}
              <Field label={t('monitor.f.group')} hint={t('monitor.f.groupHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} className="input" value={form.group ?? ''} onChange={(e) => set('group', e.target.value)} />}
              </Field>
              {form.type === 'push' && (
                <Field label={t('monitor.fe.grace')} hint={t('monitor.fe.graceHint')}>
                  {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={0} className="input num" value={form.grace ?? 300} onChange={(e) => set('grace', Number(e.target.value))} />}
                </Field>
              )}
              {form.type === 'push' && (
                <div className="callout span-2">
                  <Info />
                  <span>{t('monitor.pushCreateHint')}</span>
                </div>
              )}
            </div>
          </div>
        </section>

        {form.type === 'http' && <RequestPanel form={form} set={set} saved={!moved && !!existing.data?.hasAuthSecret} savedHeaders={savedSecretHeaders(moved ? [] : existing.data?.headers)} />}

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
                    <DraftInput
                      id={fid}
                      aria-describedby={d}
                      className="input num"
                      value={form.degradedCodes.join(', ')}
                      onText={(v) => set('degradedCodes', parseCodes(v))}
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
                <Field label={t('monitor.f.jsonPath')}>
                  {(fid) => <input id={fid} className="input mono" placeholder={t('monitor.f.eg', { v: '$.status' })} value={form.jsonPath ?? ''} onChange={(e) => set('jsonPath', e.target.value)} />}
                </Field>
                <Field label={t('monitor.f.jsonExpected')}>
                  {(fid) => <input id={fid} className="input mono" placeholder={t('monitor.f.eg', { v: 'ok' })} value={form.jsonExpected ?? ''} onChange={(e) => set('jsonExpected', e.target.value)} />}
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
                {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={form.dnsServer ?? ''} onChange={(e) => set('dnsServer', e.target.value)} placeholder="192.0.2.53" />}
              </Field>
              <Field label={t('monitor.f.dnsExpected')} className="span-2">
                {(fid) => <input id={fid} className="input mono" value={form.dnsExpected ?? ''} onChange={(e) => set('dnsExpected', e.target.value)} placeholder="192.0.2.10" />}
              </Field>
            </div>
          </section>
        )}

        {form.type === 'tls' && (
          <section className="panel">
            <div className="panel__body form-grid">
              <Field label={t('monitor.fe.tlsWarn')}>
                {(fid) => <input id={fid} type="number" min={1} className="input num" value={form.tlsWarnDays} onChange={(e) => set('tlsWarnDays', Number(e.target.value))} />}
              </Field>
            </div>
          </section>
        )}

        {form.type === 'domain' && (
          <section className="panel">
            <div className="panel__body form-grid">
              <Field label={t('monitor.fe.domainWarn')} hint={t('monitor.fe.domainWarnHint')} error={err.domainWarnDays}>
                {(fid, d) => (
                  <input
                    id={fid}
                    aria-describedby={d}
                    type="number"
                    min={1}
                    max={365}
                    className="input num"
                    value={form.domainWarnDays ?? 30}
                    onChange={(e) => set('domainWarnDays', Number(e.target.value))}
                    aria-invalid={!!err.domainWarnDays}
                  />
                )}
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
              <Field label={form.type === 'push' ? t('monitor.fe.pushEvery') : t('monitor.fe.interval')} error={err.interval}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={20} className="input num" value={form.interval} onChange={(e) => set('interval', Number(e.target.value))} aria-invalid={!!err.interval} />}
              </Field>
              <Field label={t('monitor.fe.timeout')}>
                {(fid) => <input id={fid} type="number" min={1} className="input num" value={form.timeout} onChange={(e) => set('timeout', Number(e.target.value))} />}
              </Field>
              <Field label={t('monitor.f.retries')} error={err.retries} hint={t('monitor.f.retriesHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={1} max={10} className="input num" value={form.retries} onChange={(e) => set('retries', Number(e.target.value))} aria-invalid={!!err.retries} />}
              </Field>
              <Field label={t('monitor.fe.retryInterval')} hint={t('monitor.fe.retryIntervalHint')}>
                {(fid, d) => <input id={fid} aria-describedby={d} type="number" min={5} className="input num" value={form.retryInterval} onChange={(e) => set('retryInterval', Number(e.target.value))} />}
              </Field>
            </div>
            <div className="callout">
              <Info />
              <span>
                {form.retries > 1
                  ? t('monitor.confirmSummary', { n: form.retries, s: Math.min(form.retryInterval, form.interval), total: alertDelay(form.retries, form.retryInterval, form.interval) })
                  : t('monitor.confirmFirst')}
              </span>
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
              <MonitorPicker label={t('monitor.sec.deps')} others={others} value={form.parentIds} onChange={(v) => set('parentIds', v)} />
            )}
          </div>
          <hr className="divider" />
          <div className="setting-row">
            <div className="setting-row__text">
              <strong>{t('monitor.fe.notify')}</strong>
              <span>{t('monitor.fe.notifyHint')}</span>
            </div>
            <Switch checked={form.notify} onChange={(v) => set('notify', v)} label={t('monitor.fe.notify')} />
          </div>
        </section>

        {err.form && (
          <div className="callout" data-tone="error" role="alert">
            <AlertTriangle />
            {err.form}
          </div>
        )}
        {!configKey && (
          <div className="row" style={{ justifyContent: 'flex-end' }}>
            <Link to={id ? `/monitors/${id}` : '/monitors'} className="btn btn--ghost">
              {t('action.cancel')}
            </Link>
            <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
              {id ? t('action.save') : t('monitor.create')}
            </button>
          </div>
        )}
      </fieldset>
      </form>
    </div>
  )
}

/** Where the check runs: Farranest or a machine whose agent allows it. */
function CheckFromField({ machines, value, onChange, http, retype }: { machines?: Machine[]; value: number; onChange: (v: number) => void; http: boolean; retype: boolean }) {
  const { t } = useI18n()
  const { offered, unavailable } = checkFromChoices(machines ?? [], value)
  const chosen = machines?.find((m) => m.id === value)
  const name = chosen?.name ?? t('monitor.from.gone')
  return (
    <>
      <Field label={t('monitor.f.checkFrom')} hint={t('monitor.f.checkFromHint')} className="span-2">
        {(fid, d) => (
          <select id={fid} aria-describedby={d} className="select" value={value} onChange={(e) => onChange(Number(e.target.value))}>
            <option value={0}>Farranest</option>
            {value !== 0 && machines && !offered.some((m) => m.id === value) && <option value={value}>{name}</option>}
            {offered.map((m) => (
              <option key={m.id} value={m.id}>
                {m.name}
              </option>
            ))}
          </select>
        )}
      </Field>
      {unavailable.length > 0 && (
        <ul className="field__hint span-2 stack" style={{ gap: 'var(--s-1)', margin: 0, padding: 0, listStyle: 'none' }}>
          {unavailable.map((m) => (
            <li key={m.id}>{t(`monitor.from.${m.why}`, { name: m.name })}</li>
          ))}
        </ul>
      )}
      {value !== 0 && http && (
        <div className="callout span-2">
          <Info />
          <span>
            {t('monitor.from.secrets', { name })}
            {retype && ` ${t('monitor.from.retype')}`}
          </span>
        </div>
      )}
      {value === 0 && retype && (
        <div className="callout span-2">
          <Info />
          <span>{t('monitor.from.retype')}</span>
        </div>
      )}
    </>
  )
}

/** Monitors as a short searchable checklist: the chosen ones first, then the rest by name. */
export function MonitorPicker({ label, others, value, onChange }: { label: string; others: Monitor[]; value: number[]; onChange: (v: number[]) => void }) {
  const { t } = useI18n()
  const [q, setQ] = useState('')
  const nq = q.trim().toLowerCase()
  const list = useMemo(
    () =>
      others
        .filter((o) => !nq || o.name.toLowerCase().includes(nq) || o.target.toLowerCase().includes(nq))
        .sort((a, b) => Number(value.includes(b.id)) - Number(value.includes(a.id)) || a.name.localeCompare(b.name)),
    [others, nq, value],
  )
  return (
    <div className="stack" style={{ gap: 'var(--s-2)' }}>
      <div className="row" style={{ gap: 'var(--s-3)' }}>
        <div className="search-input" style={{ marginLeft: 0 }}>
          <Search />
          <input className="input" type="search" placeholder={t('monitors.search')} aria-label={t('monitors.search')} value={q} onChange={(e) => setQ(e.target.value)} />
        </div>
        <span className="faint num" style={{ fontSize: 'var(--text-xs)' }}>
          {t('monitor.fe.depsChosen', { n: value.length })}
        </span>
      </div>
      <div className="check-list" role="group" aria-label={label}>
        {list.map((o) => (
          <label key={o.id}>
            <input type="checkbox" checked={value.includes(o.id)} onChange={(e) => onChange(e.target.checked ? [...value, o.id] : value.filter((x) => x !== o.id))} />
            <span className="truncate">{monitorLabel(o)}</span>
            <span className="faint">{t(`monitors.type.${o.type}` as Key)}</span>
          </label>
        ))}
        {list.length === 0 && <p className="faint">{t('uptime.noMatchTitle')}</p>}
      </div>
    </div>
  )
}

const METHODS = ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS']

/** Method, headers, body and authentication of an HTTP check. Secrets are write only: a blank field keeps the saved value. */
function RequestPanel({ form, set, saved, savedHeaders }: { form: MonitorInput; set: <K extends keyof MonitorInput>(k: K, v: MonitorInput[K]) => void; saved: boolean; savedHeaders: Set<string> }) {
  const { t } = useI18n()
  const headers = form.headers ?? []
  const method = form.method || 'GET'
  const setHeader = (i: number, h: Partial<(typeof headers)[number]>) => set('headers', headers.map((x, j) => (j === i ? { ...x, ...h } : x)))
  const auth = form.auth ?? ''
  return (
    <section className="panel">
      <div className="panel__header">
        <h2 className="panel__title">{t('monitor.sec.request')}</h2>
      </div>
      <div className="panel__body stack">
        <p className="muted" style={{ fontSize: 'var(--text-sm)' }}>
          {t('monitor.sec.requestHint')}
        </p>
        <div className="form-grid">
          <Field label={t('monitor.f.method')}>
            {(fid) => (
              <select id={fid} className="select mono" value={method} onChange={(e) => {
                  const m = e.target.value === 'GET' ? '' : e.target.value
                  set('method', m)
                  if (!methodHasBody(m)) set('body', '')
                }}>
                {METHODS.map((m) => (
                  <option key={m}>{m}</option>
                ))}
              </select>
            )}
          </Field>
          <Field label={t('monitor.f.auth')}>
            {(fid) => (
              <select id={fid} className="select" value={auth} onChange={(e) => set('auth', e.target.value as MonitorInput['auth'])}>
                <option value="">{t('common.none')}</option>
                <option value="basic">{t('monitor.f.authBasic')}</option>
                <option value="bearer">{t('monitor.f.authBearer')}</option>
              </select>
            )}
          </Field>
          {auth === 'basic' && (
            <Field label={t('monitor.f.authUser')}>
              {(fid) => <input id={fid} className="input" autoComplete="off" value={form.authUser ?? ''} onChange={(e) => set('authUser', e.target.value)} />}
            </Field>
          )}
          {auth !== '' && (
            <Field label={auth === 'basic' ? t('monitor.f.authPassword') : t('monitor.f.authToken')} hint={saved ? t('monitor.f.secretSaved') : t('monitor.f.secretHint')}>
              {(fid, d) => (
                <input
                  id={fid}
                  aria-describedby={d}
                  type="password"
                  className="input mono"
                  autoComplete="new-password"
                  placeholder={saved ? '••••••••' : ''}
                  value={form.authSecret ?? ''}
                  onChange={(e) => set('authSecret', e.target.value)}
                />
              )}
            </Field>
          )}
        </div>
        <div className="stack" style={{ gap: 'var(--s-2)' }}>
          <span className="field__label">{t('monitor.f.headers')}</span>
          {headers.map((h, i) => (
            <div key={i} className="row" style={{ gap: 'var(--s-2)', alignItems: 'center', flexWrap: 'wrap' }}>
              <input className="input mono" style={{ flex: '1 1 160px' }} aria-label={t('monitor.f.headerName', { n: i + 1 })} placeholder="X-Api-Key" value={h.name} onChange={(e) => setHeader(i, { name: e.target.value })} />
              <div className="row" style={{ gap: 'var(--s-2)', alignItems: 'center', flex: '2 1 260px', flexWrap: 'nowrap', minWidth: 0 }}>
                <input
                  className="input mono"
                  style={{ flex: '1 1 auto', minWidth: 0 }}
                  aria-label={t('monitor.f.headerValue', { n: i + 1 })}
                  type={h.secret ? 'password' : 'text'}
                  autoComplete={h.secret ? 'new-password' : 'off'}
                  placeholder={h.secret && savedHeaders.has(h.name.trim().toLowerCase()) ? '••••••••' : ''}
                  value={h.value}
                  onChange={(e) => setHeader(i, { value: e.target.value })}
                />
                <label className="row" style={{ gap: 6, flex: 'none' }}>
                  <input type="checkbox" checked={!!h.secret} onChange={(e) => setHeader(i, { secret: e.target.checked, value: '' })} />
                  {t('monitor.f.headerSecret')}
                </label>
                <button type="button" className="icon-btn" aria-label={t('monitor.f.headerRemove', { n: i + 1 })} onClick={() => set('headers', headers.filter((_, j) => j !== i))}>
                  <X />
                </button>
              </div>
            </div>
          ))}
          <div>
            <button type="button" className="btn btn--sm" onClick={() => set('headers', [...headers, { name: '', value: '', secret: false }])}>
              <Plus /> {t('monitor.f.headerAdd')}
            </button>
          </div>
          <span className="field__hint">{t('monitor.f.headersHint')}</span>
        </div>
        {methodHasBody(method) && (
          <Field label={t('monitor.f.body')} hint={t('monitor.f.bodyHint')}>
            {(fid, d) => <textarea id={fid} aria-describedby={d} className="textarea mono" rows={5} maxLength={65536} spellCheck={false} value={form.body ?? ''} onChange={(e) => set('body', e.target.value)} />}
          </Field>
        )}
      </div>
    </section>
  )
}
