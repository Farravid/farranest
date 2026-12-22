import { AlertTriangle, Check, PlugZap } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { ProxmoxSettings, ProxmoxTest, ProxmoxView, Settings } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Forbidden, Segmented, Switch } from '../components/ui'
import { useI18n } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { Block, FormSkeleton, SaveFoot, SectionHead, same } from './settingsKit'

// Settings › Proxmox VE: a read-only API token; the inventory shows on Infrastructure › Machines.

const TOKEN_STEPS = `pveum user add farranest@pve
pveum aclmod / -user farranest@pve -role PVEAuditor
pveum user token add farranest@pve monitor --privsep 1
pveum aclmod / -token 'farranest@pve!monitor' -role PVEAuditor`

type Draft = Omit<ProxmoxSettings, 'hasSecret'> & { secret: string }
type Cert = 'fingerprint' | 'ca'

/** The first connection starts switched on: saving it is asking for the inventory. */
const draftOf = (p: ProxmoxSettings): Draft => ({ enabled: p.enabled || !p.url, url: p.url, tokenId: p.tokenId, secret: '', fingerprint: p.fingerprint, ca: p.ca })
/** An empty secret field keeps the saved one, so it is left out of the request. */
const bodyOf = ({ secret, ...rest }: Draft) => (secret ? { ...rest, secret } : rest)
const errText = (err: unknown, fallback: string) => (err instanceof ApiError && err.message && err.message !== err.code ? err.message : fallback)

export function ProxmoxSection() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const { isAdmin } = useSession()
  const q = useQuery<Settings>('/settings')
  const saved = q.data?.proxmox
  const [d, setD] = useState<Draft | null>(null)
  const [cert, setCert] = useState<Cert>('fingerprint')
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  const [test, setTest] = useState<ProxmoxTest | { failed: string } | null>(null)
  const [testing, setTesting] = useState(false)
  useEffect(() => {
    if (saved && !d) {
      setD(draftOf(saved))
      setCert(saved.ca && !saved.fingerprint ? 'ca' : 'fingerprint')
    }
  }, [saved, d])

  const head = <SectionHead title={t('settings.proxmox')} intro={t('pve.intro')} />
  if (!isAdmin) return <Forbidden />
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!d || !saved)
    return (
      <>
        {head}
        <FormSkeleton rows={4} />
      </>
    )

  const dirty = !same(d, draftOf(saved))
  const set = (patch: Partial<Draft>) => {
    setD({ ...d, ...patch })
    setTest(null)
  }
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    setBusy(true)
    try {
      const next = await api.put<Settings>('/proxmox/settings', bodyOf(d))
      setQueryData('/settings', next)
      setD(draftOf(next.proxmox))
      invalidate('/proxmox')
      invalidate('/outbound')
      toast({ text: t('settings.saved'), undo: { action: 'settings.proxmox', target: 'proxmox' } })
    } catch (er) {
      setErr(errText(er, t('error.generic.title')))
    } finally {
      setBusy(false)
    }
  }
  const runTest = async () => {
    setTesting(true)
    setTest(null)
    try {
      setTest(await api.post<ProxmoxTest>('/proxmox/test', bodyOf(d)))
    } catch (er) {
      setTest({ failed: errText(er, t('error.generic.title')) })
    } finally {
      setTesting(false)
    }
  }

  return (
    <form onSubmit={save} noValidate>
      {head}
      {saved.enabled && <ConnectionState />}
      {saved.url && !saved.enabled && (
        <div className="callout" data-tone="warn" style={{ marginBottom: 'var(--s-4)' }}>
          <AlertTriangle aria-hidden="true" /> {t('pve.readingOff')}
        </div>
      )}
      <Block title={t('pve.connection')} hint={t('pve.enabledHint')} control={<Switch checked={d.enabled} onChange={(v) => set({ enabled: v })} label={t('pve.enabled')} />}>
        <div className="set-block__body form-grid">
          <Field label={t('pve.url')} hint={t('pve.urlHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" placeholder="https://pve.home.arpa:8006" value={d.url} onChange={(e) => set({ url: e.target.value })} />}
          </Field>
          <Field label={t('pve.tokenId')} hint={t('pve.tokenIdHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" autoComplete="off" placeholder="farranest@pve!monitor" value={d.tokenId} onChange={(e) => set({ tokenId: e.target.value })} />}
          </Field>
          <Field label={t('pve.secret')} hint={saved.hasSecret ? t('pve.secretSaved') : t('pve.secretHint')}>
            {(fid, h) => (
              <input
                id={fid}
                aria-describedby={h}
                type="password"
                autoComplete="off"
                className="input mono"
                placeholder={saved.hasSecret ? '••••••••' : '00000000-0000-0000-0000-000000000000'}
                value={d.secret}
                onChange={(e) => set({ secret: e.target.value })}
              />
            )}
          </Field>
          <div className="field span-2">
            <span className="field__label">
              {t('pve.cert')}
            </span>
            <Segmented<Cert>
              label={t('pve.cert')}
              value={cert}
              onChange={(v) => {
                setCert(v)
                set(v === 'ca' ? { fingerprint: '' } : { ca: '' })
              }}
              options={[
                { value: 'fingerprint', label: t('pve.cert.fingerprint') },
                { value: 'ca', label: t('pve.cert.ca') },
              ]}
            />
            <span className="field__hint">{t('pve.certHint')}</span>
          </div>
          {cert === 'fingerprint' ? (
            <Field label={t('pve.fingerprint')} hint={t('pve.fingerprintHint')} className="span-2">
              {(fid, h) => <input id={fid} aria-describedby={h} className="input mono" placeholder="3F:7A:C2:…:B1:4D" value={d.fingerprint} onChange={(e) => set({ fingerprint: e.target.value })} />}
            </Field>
          ) : (
            <Field label={t('pve.ca')} hint={t('pve.caHint')} className="span-2">
              {(fid, h) => <textarea id={fid} aria-describedby={h} className="textarea mono" rows={6} placeholder="-----BEGIN CERTIFICATE-----" value={d.ca} onChange={(e) => set({ ca: e.target.value })} />}
            </Field>
          )}
          <div className="span-2 stack" style={{ gap: 'var(--s-2)' }}>
            <button type="button" className="btn btn--sm" style={{ alignSelf: 'flex-start' }} onClick={runTest} disabled={testing || !d.url || !d.tokenId} aria-busy={testing}>
              <PlugZap /> {testing ? t('ai.testing') : t('pve.test')}
            </button>
            {test && <TestResult r={test} />}
          </div>
          <details className="form-group span-2">
            <summary>{t('pve.howToken')}</summary>
            <p className="set-note">{t('pve.howTokenIntro')}</p>
            <pre className="code-block">{TOKEN_STEPS}</pre>
            <p className="set-note">{t('pve.howTokenSecret')}</p>
          </details>
        </div>
      </Block>
      {err && (
        <div className="callout" data-tone="error" role="alert">
          <AlertTriangle aria-hidden="true" /> {err}
        </div>
      )}
      <SaveFoot dirty={dirty} busy={busy} note={!dirty && !saved.url ? t('pve.notConnected') : undefined} />
    </form>
  )
}

function Excess({ list }: { list: string[] }) {
  const { t } = useI18n()
  return (
    <div className="callout" data-tone="error" role="alert">
      <AlertTriangle aria-hidden="true" />
      <span>
        {t('pve.excess', { list: list.join(', ') })}
      </span>
    </div>
  )
}

function TestResult({ r }: { r: ProxmoxTest | { failed: string } }) {
  const { t } = useI18n()
  if ('failed' in r || !r.ok)
    return (
      <div className="callout" data-tone="error" role="alert">
        <AlertTriangle aria-hidden="true" /> {'failed' in r ? r.failed : (r.error ?? t('error.generic.title'))}
      </div>
    )
  if (r.excess?.length) return <Excess list={r.excess} />
  return (
    <div className="callout" role="status">
      <Check aria-hidden="true" /> {t('pve.testOk', { v: r.version ?? '?', nodes: r.nodes, guests: r.guests })}
    </div>
  )
}

const AMBIGUOUS = { mac: 'pve.ambiguousMac', name: 'pve.ambiguous', machines: 'pve.ambiguousMachines', contested: 'pve.contestedMac', cards: 'pve.ambiguousCards' } as const

/** What the last read found, under the form: the person sees whether the saved token works. */
export function Ambiguous({ v }: { v: ProxmoxView }) {
  const { t } = useI18n()
  return (v.ambiguous ?? []).map((a) => (
    <div key={`${a.machineId} ${a.guests[0]?.ref}`} className="callout" data-tone="warn">
      <AlertTriangle aria-hidden="true" />
      <span>{t(AMBIGUOUS[a.by], { machine: a.machineName, others: (a.others ?? []).join(', '), guests: a.guests.map((g) => `${g.name} (${t(g.ref.startsWith('lxc/') ? 'pve.ct' : 'pve.vm', { id: g.ref.split('/')[1] })})`).join(', ') })}</span>
    </div>
  ))
}

export function Missing({ v }: { v: ProxmoxView }) {
  const { t } = useI18n()
  if (v.state !== 'insufficient') return null
  return (
    <div className="callout" data-tone="warn" role="alert">
      <AlertTriangle aria-hidden="true" />
      <span>{t('pve.missing', { list: (v.missing ?? []).join(', ') })}</span>
    </div>
  )
}

function ConnectionState() {
  const { t, fmt } = useI18n()
  const { data } = useQuery<ProxmoxView>('/proxmox')
  if (!data || data.state === 'off') return null
  return (
    <Block title={t('pve.state')}>
      <div className="set-block__body stack" style={{ gap: 'var(--s-2)' }}>
        {data.state === 'refused' ? (
          <Excess list={data.excess ?? []} />
        ) : data.state === 'error' ? (
          <div className="callout" data-tone="error" role="alert">
            <AlertTriangle aria-hidden="true" /> {data.error}
          </div>
        ) : (
          <p className="set-note">
            {t('pve.stateOk', { v: data.version ?? '?', nodes: data.nodes?.length ?? 0, guests: data.guests?.length ?? 0 })}
            {data.lastRead && ` · ${t('pve.lastRead', { when: fmt.rel(data.lastRead) })}`}{' '}
            <Link to="/infrastructure/machines">{t('pve.seeInventory')}</Link>
          </p>
        )}
        <Missing v={data} />
        <Ambiguous v={data} />
        {data.state !== 'ok' && data.state !== 'insufficient' && <p className="set-note">{data.lastRead ? t('pve.lastRead', { when: fmt.rel(data.lastRead) }) : t('pve.neverRead')}</p>}
      </div>
    </Block>
  )
}
