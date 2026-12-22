import { AlertTriangle, ArrowDown, ArrowUp, Trash2 } from 'lucide-react'
import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { setQueryData, useQuery } from '../api/store'
import type { Monitor, StatusPageItem, StatusPageSettings } from '../api/types'
import { useFeedback } from '../components/feedback'
import { ErrorState, Field, Forbidden, Switch } from '../components/ui'
import { useI18n } from '../i18n'
import { useSession } from '../session'
import { MonitorPicker } from './MonitorEditor'
import { monitorLabel } from './MonitorList'
import { Block, FormSkeleton, SaveFoot, SectionHead, same } from './settingsKit'

// Settings › Status page: which monitors the public page shows, and under which names.

type Draft = Pick<StatusPageSettings, 'enabled' | 'title' | 'items'>
const draftOf = (p: StatusPageSettings): Draft => ({ enabled: p.enabled, title: p.title, items: p.items })

/** A name with an address or a path in it is left for the person to write: this one gets published. */
const publicName = (m: Monitor) => {
  const n = monitorLabel(m)
  return /[.:/@]/.test(n) ? '' : n.slice(0, 60)
}

export function StatusPageSection() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const { isAdmin } = useSession()
  const q = useQuery<StatusPageSettings>(isAdmin ? '/status-page' : null)
  const mq = useQuery<Monitor[]>('/monitors')
  const saved = q.data
  const [d, setD] = useState<Draft | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState('')
  useEffect(() => {
    if (saved && !d) setD(draftOf(saved))
  }, [saved, d])
  const byId = useMemo(() => new Map((mq.data ?? []).map((m) => [m.id, m])), [mq.data])

  if (!isAdmin) return <Forbidden />
  const head = <SectionHead title={t('settings.statusPage')} intro={t('sp.intro')} />
  const failed = q.error ? q : mq.error ? mq : null
  if (failed) return <ErrorState error={failed.error} onRetry={failed.reload} />
  if (!d || !saved || !mq.data)
    return (
      <>
        {head}
        <FormSkeleton rows={4} />
      </>
    )

  const setItem = (id: number, patch: Partial<StatusPageItem>) => setD({ ...d, items: d.items.map((x) => (x.monitorId === id ? { ...x, ...patch } : x)) })
  const choose = (ids: number[]) =>
    setD({
      ...d,
      items: ids.map((id) => {
        const m = byId.get(id)
        return d.items.find((x) => x.monitorId === id) ?? { monitorId: id, name: m ? publicName(m) : '', group: '' }
      }),
    })
  const move = (i: number, by: number) => {
    const items = [...d.items]
    ;[items[i], items[i + by]] = [items[i + by], items[i]]
    setD({ ...d, items })
  }
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    setBusy(true)
    try {
      const next = await api.put<StatusPageSettings>('/status-page', d)
      setQueryData('/status-page', next)
      setD(draftOf(next))
      toast({ text: t('settings.saved'), undo: { action: 'settings.statuspage', target: 'statuspage' } })
    } catch (er) {
      setErr(er instanceof ApiError && er.message && er.message !== er.code ? er.message : t('error.generic.title'))
    } finally {
      setBusy(false)
    }
  }
  const groups = [...new Set(d.items.map((x) => x.group.trim()).filter(Boolean))]

  return (
    <form onSubmit={save} noValidate>
      {head}
      <Block title={t('sp.publish')} hint={t('sp.publishHint')} control={<Switch checked={d.enabled} onChange={(v) => setD({ ...d, enabled: v })} label={t('sp.publish')} />}>
        <div className="set-block__body stack">
          {saved.listenError ? (
            <div className="callout" data-tone="error" role="alert">
              <AlertTriangle aria-hidden="true" />
              <span>{t('sp.listenError', { address: saved.address, error: saved.listenError })}</span>
            </div>
          ) : (
            <p className="set-note">{t(saved.listening ? 'sp.listening' : 'sp.closed', { address: saved.address })}</p>
          )}
          <Field label={t('sp.title')} hint={t('sp.titleHint')}>
            {(fid, h) => <input id={fid} aria-describedby={h} className="input" maxLength={60} placeholder={t('sp.titleDefault')} value={d.title} onChange={(e) => setD({ ...d, title: e.target.value })} />}
          </Field>
        </div>
      </Block>
      <Block title={t('sp.choose')} hint={t('sp.chooseHint')}>
        <div className="set-block__body">
          <MonitorPicker label={t('sp.choose')} others={mq.data} value={d.items.map((x) => x.monitorId)} onChange={choose} />
        </div>
      </Block>
      {d.items.length > 0 && (
        <Block title={t('sp.names')} hint={t('sp.namesHint')}>
          <ol className="sp-items">
            {d.items.map((it, i) => {
              const m = byId.get(it.monitorId)
              const own = m ? monitorLabel(m) : `#${it.monitorId}`
              return (
                <li key={it.monitorId}>
                  <Field label={t('sp.name')} hint={t('sp.monitor', { name: own })}>
                    {(fid, h) => <input id={fid} aria-describedby={h} className="input" maxLength={60} required value={it.name} onChange={(e) => setItem(it.monitorId, { name: e.target.value })} />}
                  </Field>
                  <Field label={t('sp.group')}>
                    {(fid) => <input id={fid} className="input" maxLength={60} list="sp-groups" placeholder={t('sp.groupNone')} value={it.group} onChange={(e) => setItem(it.monitorId, { group: e.target.value })} />}
                  </Field>
                  <div className="sp-items__actions">
                    <button type="button" className="icon-btn" aria-label={t('ov.moveUp', { name: own })} disabled={i === 0} onClick={() => move(i, -1)}>
                      <ArrowUp />
                    </button>
                    <button type="button" className="icon-btn" aria-label={t('ov.moveDown', { name: own })} disabled={i === d.items.length - 1} onClick={() => move(i, 1)}>
                      <ArrowDown />
                    </button>
                    <button type="button" className="icon-btn" aria-label={t('sp.remove', { name: own })} onClick={() => choose(d.items.filter((x) => x !== it).map((x) => x.monitorId))}>
                      <Trash2 />
                    </button>
                  </div>
                </li>
              )
            })}
          </ol>
          <datalist id="sp-groups">
            {groups.map((g) => (
              <option key={g} value={g} />
            ))}
          </datalist>
        </Block>
      )}
      {err && (
        <div className="callout" data-tone="error" role="alert">
          <AlertTriangle aria-hidden="true" /> {err}
        </div>
      )}
      <SaveFoot dirty={!same(d, draftOf(saved))} busy={busy} />
    </form>
  )
}
