import { Activity, AlertTriangle, Archive, ArchiveRestore, ArrowDown, ArrowUp, ChevronDown, EyeOff, Hand, ImageUp, LayoutGrid, MessageSquare, MoreHorizontal, Pencil, Plus, Radar, RotateCcw, SlidersHorizontal, Trash2 } from 'lucide-react'
import { useEffect, useMemo, useRef, useState, type ChangeEvent, type FormEvent, type ReactNode } from 'react'
import { ApiError, api } from '../api/client'
import { invalidate, setQueryData, useQuery } from '../api/store'
import type { HandsOff, IgnoredItem, Monitor, Service } from '../api/types'
import { useFeedback } from '../components/feedback'
import { setHandsOff, useHandsOff } from '../components/HandsOff'
import { EmptyState, ErrorState, Field, LiveDot, LoginMark, Menu, PageHeader, Skeleton, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { openChat, useChatStatus } from '../lib/chat'
import { ServiceIcon } from '../lib/icons'
import { MAX_IMAGE, readImage } from '../lib/ownImage'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'
import { groupRank } from '../lib/groups'
import { ignoredName } from '../lib/ignored'
import { HALF, Jobs, MapSummary, Machines, NeedsAttention, Sec, StatusStrip, Updates, WaitingForYou, Weather, host, type LayoutSection, type OverviewLayout, type SectionId } from './OverviewSections'

const LAYOUT = '/account/overview'

export function Home({ query }: { query: URLSearchParams }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const chat = useChatStatus()
  const layout = useQuery<OverviewLayout>(LAYOUT)
  const [editing, setEditing] = useState<Service | 'new' | null>(query.get('add') ? 'new' : null)
  const [arranging, setArranging] = useState(false)

  useEffect(() => {
    if (query.get('add')) setEditing('new')
  }, [query])

  // The approval a notice leads to, also with its section hidden.
  const review = Number(query.get('review')) || undefined
  const visible = (layout.data?.sections ?? []).filter((s) => s.visible || (review && s.id === 'waiting')).map((s) => s.id)
  const render: Record<SectionId, () => ReactNode> = {
    status: () => <StatusStrip />,
    attention: () => <NeedsAttention />,
    waiting: () => <WaitingForYou focus={review} />,
    machines: () => <Machines />,
    services: () => <Services onEdit={setEditing} showIgnored={!!query.get('ignored')} />,
    map: () => <MapSummary />,
    jobs: () => <Jobs />,
    updates: () => <Updates />,
    weather: () => <Weather />,
  }
  // Two half-width sections in a row share a line; a half one on its own takes the whole width.
  const span = (i: number) => {
    const id = visible[i]
    if (!HALF.has(id)) return 'wide'
    let run = 0
    for (let j = i; j >= 0 && HALF.has(visible[j]); j--) run++
    const prevHalf = i > 0 && HALF.has(visible[i - 1]) && run % 2 === 0
    const nextHalf = i + 1 < visible.length && HALF.has(visible[i + 1])
    return prevHalf || nextHalf ? 'half' : 'wide'
  }

  return (
    <div className="page">
      <PageHeader
        title={t('nav.overview')}
        actions={
          <>
            {chat.data?.enabled && (
              <button className="btn" onClick={() => openChat()}>
                <MessageSquare /> {t('chat.title')}
              </button>
            )}
            <button className="btn" aria-expanded={arranging} aria-controls="ov-arrange" onClick={() => setArranging((v) => !v)}>
              <SlidersHorizontal /> {t('ov.arrange')}
            </button>
            {isAdmin && (
              <button className="btn btn--primary" onClick={() => setEditing('new')}>
                <Plus /> {t('home.addService')}
              </button>
            )}
          </>
        }
      />
      {arranging && layout.data && <Arrange layout={layout.data} onClose={() => setArranging(false)} />}
      {layout.error ? (
        <ErrorState error={layout.error} onRetry={layout.reload} />
      ) : !layout.data ? (
        <div className="ov-grid" aria-busy="true">
          <Skeleton h={64} r={12} />
          <Skeleton h={240} r={12} />
        </div>
      ) : visible.length === 0 ? (
        <EmptyState icon={<LayoutGrid />} title={t('ov.noneTitle')} body={t('ov.noneBody')} action={<button className="btn" onClick={() => setArranging(true)}>{t('ov.arrange')}</button>} />
      ) : (
        <div className="ov-grid">
          {visible.map((id, i) => (
            <div key={id} className="ov-cell" data-span={span(i)}>
              {render[id]()}
            </div>
          ))}
        </div>
      )}
      {editing && (
        <ServiceDialog
          service={editing === 'new' ? null : editing}
          onClose={() => {
            setEditing(null)
            if (query.get('add')) navigate('/', true)
          }}
        />
      )}
    </div>
  )
}

// ---------- arranging ----------

/** Show, hide and reorder the sections. Saved on every change, for this person only. */
function Arrange({ layout, onClose }: { layout: OverviewLayout; onClose: () => void }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [said, setSaid] = useState('')
  const focusAfter = useRef<string | null>(null)
  const list = layout.sections

  useEffect(() => {
    if (!focusAfter.current) return
    document.getElementById(focusAfter.current)?.focus()
    focusAfter.current = null
  })

  const save = async (next: LayoutSection[]) => {
    setQueryData(LAYOUT, { sections: next, custom: true })
    try {
      // The answer is not put on screen: by then there may be a newer order.
      await api.put<OverviewLayout>(LAYOUT, { sections: next })
    } catch {
      setQueryData(LAYOUT, layout)
      toast({ text: t('ov.saveFailed'), tone: 'error' })
    }
  }
  const name = (id: SectionId) => t(`ov.sec.${id}` as Key)
  const move = (i: number, d: -1 | 1) => {
    const next = [...list]
    const [s] = next.splice(i, 1)
    next.splice(i + d, 0, s)
    const to = i + d
    // Keep focus on the arrow that was pressed; at the end of the list it is disabled, so take the other one.
    const dir = (to === 0 && d < 0) || (to === next.length - 1 && d > 0) ? (d < 0 ? 'down' : 'up') : d < 0 ? 'up' : 'down'
    focusAfter.current = `ovcfg-${s.id}-${dir}`
    setSaid(t('ov.moved', { name: name(s.id), n: to + 1, total: next.length }))
    void save(next)
  }
  const reset = async () => {
    try {
      setQueryData(LAYOUT, await api.del<OverviewLayout>(LAYOUT))
      setSaid(t('ov.resetDone'))
      toast({ text: t('ov.resetDone') })
    } catch {
      toast({ text: t('ov.saveFailed'), tone: 'error' })
    }
  }

  return (
    <section className="panel ov-arrange" id="ov-arrange" aria-labelledby="ov-arrange-title">
      <div className="panel__header">
        <h2 className="panel__title" id="ov-arrange-title">
          {t('ov.arrangeTitle')}
        </h2>
        <span className="faint">{t('ov.arrangeHint')}</span>
      </div>
      <ol className="ov-arrange__list">
        {list.map((s, i) => (
          <li key={s.id} data-hidden={!s.visible || undefined}>
            <Switch checked={s.visible} label={t('ov.showSection', { name: name(s.id) })} onChange={(v) => void save(list.map((x) => (x.id === s.id ? { ...x, visible: v } : x)))} />
            <div className="ov-arrange__text">
              <strong>{name(s.id)}</strong>
              <span>{t(`ov.desc.${s.id}` as Key)}</span>
            </div>
            <button type="button" className="icon-btn" id={`ovcfg-${s.id}-up`} aria-label={t('ov.moveUp', { name: name(s.id) })} disabled={i === 0} onClick={() => move(i, -1)}>
              <ArrowUp />
            </button>
            <button type="button" className="icon-btn" id={`ovcfg-${s.id}-down`} aria-label={t('ov.moveDown', { name: name(s.id) })} disabled={i === list.length - 1} onClick={() => move(i, 1)}>
              <ArrowDown />
            </button>
          </li>
        ))}
      </ol>
      <div className="panel__foot row">
        <button type="button" className="btn btn--ghost" disabled={!layout.custom} onClick={reset}>
          <RotateCcw /> {t('ov.reset')}
        </button>
        <span className="spacer" />
        <button type="button" className="btn" onClick={onClose}>
          {t('ov.done')}
        </button>
      </div>
      <p className="sr-only" aria-live="polite">
        {said}
      </p>
    </section>
  )
}

// ---------- services ----------

function Services({ onEdit, showIgnored }: { onEdit: (s: Service) => void; showIgnored: boolean }) {
  const { t, fmt } = useI18n()
  const { isAdmin, can } = useSession()
  const { confirm, toast } = useFeedback()
  const services = useQuery<Service[]>('/services?archived=1', 30000)
  const active = useMemo(() => services.data?.filter((s) => !s.archived), [services.data])
  const monitors = useQuery<Monitor[]>('/monitors', 30000)
  const marks = useQuery<HandsOff[]>('/hands-off').data
  const marked = new Set(marks?.filter((m) => m.kind === 'service').map((m) => m.ref))
  const why = useMemo(() => new Map((monitors.data ?? []).map((m) => [m.id, m.lastMessage])), [monitors.data])
  // On a phone a group whose services are all up folds into one line until opened (the CSS hides its cells).
  const [unfolded, setUnfolded] = useState<Set<string>>(new Set())

  const groups = useMemo(() => {
    const m = new Map<string, Service[]>()
    for (const s of [...(active ?? [])].sort((a, b) => a.order - b.order || a.name.localeCompare(b.name))) {
      const g = s.group || t('home.ungrouped')
      m.set(g, [...(m.get(g) ?? []), s])
    }
    // Farranest's own groups (internal/catalog) in a fixed order, then a person's, then the ungrouped.
    const rank = (g: string) => (g === t('home.ungrouped') ? Infinity : groupRank(g))
    return [...m.entries()].sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b))
  }, [active, t])

  const fail = (e: unknown) => toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })
  const archive = async (s: Service) => {
    const ok = await confirm({ title: t('archive.serviceTitle', { name: s.name }), body: t('archive.serviceBody'), action: t('archive.serviceAction') })
    if (!ok) return
    let kept: string[]
    try {
      kept = (await api.post<Service>(`/services/${s.id}/archive`)).keptMonitors ?? []
    } catch (e) {
      return fail(e)
    }
    ;['/services', '/monitors', '/uptime'].forEach((k) => invalidate(k))
    const text = kept.length ? t('archive.archivedKept', { name: s.name, monitors: kept.join(', ') }) : t('archive.archived', { name: s.name })
    toast({ text, undo: { action: 'service.archive', target: `service:${s.id}` } })
  }
  const remove = async (s: Service) => {
    const ok = await confirm({ title: t('home.removeTitle', { name: s.name }), body: t('home.removeBody'), action: t('home.remove'), danger: true })
    if (!ok) return
    try {
      await api.del(`/services/${s.id}`)
    } catch (e) {
      return fail(e)
    }
    invalidate('/services')
    toast({ text: t('home.removed', { name: s.name }), undo: { action: 'service.delete', target: `service:${s.id}` } })
  }

  return (
    <Sec id="services" title={t('ov.sec.services')} count={active?.length} link={{ to: '/monitors', label: t('ov.allMonitors') }}>
      {services.error ? (
        <ErrorState error={services.error} onRetry={services.reload} />
      ) : !active ? (
        <div className="ov-svc" aria-busy="true">
          {[0, 1].map((g) => (
            <div className="ov-svc__group" key={g}>
              <div className="ov-svc__label">
                <Skeleton w={90} />
              </div>
              <div className="ov-svc__cells">
                {[0, 1, 2, 3].map((i) => (
                  <div className="ov-svc__cell" key={i}>
                    <Skeleton w="70%" />
                  </div>
                ))}
              </div>
            </div>
          ))}
        </div>
      ) : active.length === 0 ? (
        <EmptyState
          icon={<LayoutGrid />}
          title={t('home.emptyTitle')}
          body={t('home.emptyBody')}
          action={
            isAdmin && (
              <Link to="/settings/discovery" className="btn">
                <Radar /> {t('home.connectDocker')}
              </Link>
            )
          }
        />
      ) : (
        <div className="ov-svc">
          {groups.map(([g, list]) => {
            const foldable = list.every((s) => s.status === 'up')
            const folded = foldable && !unfolded.has(g)
            return (
            <div className="ov-svc__group" key={g} role="group" aria-labelledby={`svc-g-${g}`} data-folded={folded || undefined}>
              <div className="ov-svc__label">
                <span id={`svc-g-${g}`}>{g}</span>
                <span className="num faint ov-svc__count">{list.length}</span>
                {foldable && (
                  <button
                    type="button"
                    className="ov-svc__fold"
                    aria-expanded={!folded}
                    onClick={() => setUnfolded((u) => new Set(folded ? [...u, g] : [...u].filter((x) => x !== g)))}
                  >
                    {t('ov.svcAllUp', { n: list.length })} <ChevronDown size={14} aria-hidden="true" />
                  </button>
                )}
              </div>
              <ul className="ov-svc__cells">
                {list.map((s) => {
                  const bad = s.status === 'down' || s.status === 'degraded'
                  const last = s.latency.at(-1)
                  return (
                    <li className="ov-svc__cell" key={s.id} data-status={s.status}>
                      <LiveDot status={s.status} />
                      <ServiceIcon icon={s.icon} name={s.name} image={s.image} size="sm" />
                      <div className="ov-svc__main">
                        <div className="ov-svc__top">
                          <a className="ov-strong truncate" href={s.url || undefined} target="_blank" rel="noopener noreferrer" title={t('home.open', { name: s.name })}>
                            {s.name}
                          </a>
                          <LoginMark login={s.login} />
                          {marked.has(String(s.id)) && <Hand className="handsoff-mark" role="img" aria-label={t('handsoff.title')} />}
                          <span className="num faint ov-svc__lat">
                            {s.status === 'off' || s.status === 'retired' || s.status === 'paused' || s.status === 'maintenance'
                              ? t(`status.${s.status}` as Key)
                              : bad
                                ? ''
                                : last != null && s.monitorId
                                  ? fmt.ms(last)
                                  : ''}
                          </span>
                        </div>
                        {bad ? (
                          <p className="ov-why ov-clamp" data-status={s.status}>
                            {(s.monitorId && why.get(s.monitorId)) || t(`status.${s.status}` as Key)}
                          </p>
                        ) : (
                          s.usage &&
                          s.status !== 'off' &&
                          s.status !== 'retired' && (
                            <span
                              className="num faint truncate ov-svc__usage"
                              title={t(s.usage.containers.length === 1 ? 'home.usageOne' : 'home.usage', { n: s.usage.containers.length, list: s.usage.containers.join(', ') })}
                            >
                              <span>CPU {fmt.pct(s.usage.cpuPct, 1)}</span>
                              <span>RAM {fmt.bytes(s.usage.memBytes)}</span>
                            </span>
                          )
                        )}
                      </div>
                      {isAdmin && (
                        <div className="ov-svc__menu">
                          <Menu
                            label={t('home.serviceMenu', { name: s.name })}
                            trigger={<MoreHorizontal />}
                            items={[
                              s.monitorId ? { label: t('home.viewUptime'), icon: <Activity />, href: `#/monitors/${s.monitorId}` } : { label: t('home.addMonitor'), icon: <Plus />, href: `#/monitors/new?service=${s.id}` },
                              { label: t('action.edit'), icon: <Pencil />, onSelect: () => onEdit(s) },
                              { label: t('archive.action'), icon: <Archive />, onSelect: () => archive(s) },
                              ...(can('destructive')
                                ? [
                                    { separator: true, label: '' },
                                    { label: t('home.remove'), icon: <Trash2 />, onSelect: () => remove(s), danger: true },
                                  ]
                                : []),
                            ]}
                          />
                        </div>
                      )}
                    </li>
                  )
                })}
              </ul>
            </div>
            )
          })}
        </div>
      )}
      <ArchivedServices onError={fail} />
      <IgnoredItems onError={fail} show={showIgnored} />
    </Sec>
  )
}

/** Archived services: out of the tiles, one click away, never deleted. */
function ArchivedServices({ onError }: { onError: (e: unknown) => void }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const { data } = useQuery<Service[]>('/services?archived=1')
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState<number | null>(null)
  const list = (data ?? []).filter((s) => s.archived)
  if (list.length === 0) return null
  const unarchive = async (s: Service) => {
    setBusy(s.id)
    try {
      await api.post<Service>(`/services/${s.id}/unarchive`)
      ;['/services', '/monitors', '/uptime'].forEach((k) => invalidate(k))
      toast({ text: t('archive.unarchived', { name: s.name }), undo: { action: 'service.unarchive', target: `service:${s.id}` } })
    } catch (e) {
      onError(e)
    } finally {
      setBusy(null)
    }
  }
  return (
    <section className="archived" aria-labelledby="archived-title">
      <button className="btn btn--ghost btn--sm archived__toggle" aria-expanded={open} aria-controls="archived-list" onClick={() => setOpen((o) => !o)}>
        <Archive /> <span id="archived-title">{open ? t('home.archivedHide') : t('home.archivedShow', { n: list.length })}</span>
      </button>
      {open && (
        <div className="panel tray" id="archived-list">
          <p className="muted archived__hint">{t('home.archivedHint')}</p>
          <div className="tray__list">
            {list.map((s) => (
              <div className="tray__item" key={s.id}>
                <ServiceIcon icon={s.icon} name={s.name} image={s.image} size="sm" />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div className="tray__name">
                    <span className="truncate">{s.name}</span>
                    <LoginMark login={s.login} />
                  </div>
                  <div className="tray__meta truncate">
                    {s.group ? `${s.group} · ` : ''}
                    {host(s.url)}
                  </div>
                </div>
                {isAdmin && (
                  <button className="btn btn--sm" disabled={busy === s.id} aria-busy={busy === s.id} onClick={() => unarchive(s)}>
                    <ArchiveRestore /> {t('archive.unarchive')}
                  </button>
                )}
              </div>
            ))}
          </div>
        </div>
      )}
    </section>
  )
}

/** What Farranest would add on its own and does not, because someone removed it. */
function IgnoredItems({ onError, show }: { onError: (e: unknown) => void; show: boolean }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { toast } = useFeedback()
  const { data } = useQuery<IgnoredItem[]>('/ignored')
  const [open, setOpen] = useState(show)
  const [busy, setBusy] = useState('')
  const section = useRef<HTMLElement>(null)
  const list = data ?? []
  const listed = list.length > 0
  useEffect(() => {
    if (show && listed) setOpen(true)
  }, [show, listed])
  // After the list is drawn: scrolling before leaves it below the screen.
  useEffect(() => {
    if (show && listed && open) section.current?.scrollIntoView()
  }, [show, listed, open])
  if (list.length === 0) return null
  const stop = async (it: IgnoredItem) => {
    setBusy(it.kind + it.ref)
    try {
      await api.post('/ignored/stop', { kind: it.kind, ref: it.ref })
      invalidate('/ignored')
      toast({ text: t('ignored.stopped', { name: ignoredName(it, t) }), undo: { action: 'ignored.stop', target: `ignored:${it.kind}:${it.ref}` } })
    } catch (e) {
      onError(e)
    } finally {
      setBusy('')
    }
  }
  return (
    <section ref={section} className="archived" aria-labelledby="ignored-title">
      <button className="btn btn--ghost btn--sm archived__toggle" aria-expanded={open} aria-controls="ignored-list" onClick={() => setOpen((o) => !o)}>
        <EyeOff /> <span id="ignored-title">{open ? t('ignored.hide') : t('ignored.show', { n: list.length })}</span>
      </button>
      {open && (
        <div className="panel tray" id="ignored-list">
          <p className="muted archived__hint">{t('ignored.hint')}</p>
          <div className="tray__list">
            {list.map((it) => (
              <div className="tray__item" key={it.kind + it.ref}>
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div className="tray__name">
                    <span className="truncate">{ignoredName(it, t)}</span>
                  </div>
                  <div className="tray__meta truncate">
                    {[t(`ignored.kind.${it.kind}`), it.severity && t(`threshold.${it.severity}`).toLowerCase(), it.machine].filter(Boolean).join(' · ')}
                  </div>
                </div>
                {isAdmin && (
                  <button className="btn btn--sm" disabled={busy === it.kind + it.ref} aria-busy={busy === it.kind + it.ref} aria-label={t('ignored.stopOf', { name: ignoredName(it, t) })} onClick={() => stop(it)}>
                    <RotateCcw /> {t('ignored.stop')}
                  </button>
                )}
              </div>
            ))}
          </div>
        </div>
      )}
    </section>
  )
}

function ServiceDialog({ service, onClose }: { service: Service | null; onClose: () => void }) {
  const { t } = useI18n()
  const groups = [...new Set((useQuery<Service[]>('/services?archived=1').data ?? []).filter((s) => !s.archived).map((s) => s.group).filter(Boolean))]
  const { toast } = useFeedback()
  const ref = useRef<HTMLDialogElement>(null)
  const initial = {
    name: service?.name ?? '',
    url: service?.url ?? 'https://',
    group: service?.group ?? '',
    icon: service?.icon ?? '',
    description: service?.description ?? '',
    createMonitor: true,
    loginSet: service?.loginSet ?? '',
  }
  const [form, setForm] = useState(initial)
  const marked = !!useHandsOff('service', service?.id ?? '').mark
  // Undefined until it is touched, because the marks may load after the form.
  const [handsOff, setHandsOffForm] = useState<boolean>()
  const [login, setLogin] = useState<'auto' | 'with' | 'none'>(!initial.loginSet ? 'auto' : initial.loginSet === 'none' ? 'none' : 'with')
  // The image picked, null to remove the one it has, undefined to leave it as it is.
  const [picked, setPicked] = useState<{ file: File; src: string } | null>()
  const image = picked === undefined ? service?.image : picked?.src
  // What the server has: after a failed upload, trying again must not add the card twice.
  const saved = useRef(service && { id: service.id, values: initial })
  const [err, setErr] = useState<Record<string, string>>({})
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    ref.current?.showModal()
  }, [])

  const set = (k: keyof typeof form) => (e: ChangeEvent<HTMLInputElement>) =>
    setForm((f) => ({ ...f, [k]: e.target.type === 'checkbox' ? e.target.checked : e.target.value }))

  const pick = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    let problem = ''
    if (file.size > MAX_IMAGE) problem = t('form.imageTooLarge')
    else
      try {
        setPicked({ file, src: await readImage(file) })
      } catch {
        problem = t('form.imageBad')
      }
    setErr((prev) => ({ ...prev, image: problem }))
  }

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    const errors: Record<string, string> = {}
    if (!form.name.trim()) errors.name = t('form.required')
    try {
      const u = new URL(form.url)
      if (!/^https?:$/.test(u.protocol)) throw 0
    } catch {
      errors.url = t('form.invalidUrl')
    }
    if (login === 'with' && !form.loginSet.trim()) errors.login = t('form.required')
    setErr(errors)
    if (Object.keys(errors).length) return
    setBusy(true)
    const values = { ...form, loginSet: login === 'with' ? form.loginSet.trim() : login === 'none' ? 'none' : '' }
    // Only what changed: the server tells a change of the sign-in alone from an
    // edit, and the group shown may be a translation of the stored one.
    const before = saved.current?.values ?? initial
    const changed = Object.fromEntries(Object.entries(values).filter(([k, v]) => v !== before[k as keyof typeof before]))
    const newImage = picked !== undefined && (!!picked || !!service?.image)
    const newMark = handsOff !== undefined && handsOff !== marked
    const edited = Object.keys(changed).length > 0 || !(newImage || newMark)
    let fieldsSaved = false
    let imageStep = false
    try {
      let id = saved.current?.id
      if (id === undefined) id = (await api.post<Service>('/services', values)).id
      else if (edited) await api.patch(`/services/${id}`, changed)
      fieldsSaved = !saved.current || edited
      saved.current = { id, values }
      invalidate('/services')
      invalidate('/monitors')
      if (newMark && id !== undefined) await setHandsOff('service', id, handsOff)
      if (newImage) {
        imageStep = true
        if (picked) {
          const body = new FormData()
          body.append('file', picked.file)
          await api.upload(`/services/${id}/image`, body)
        } else await api.del(`/services/${id}/image`)
        invalidate('/services')
      }
      toast({
        text: service ? t('home.saved', { name: form.name }) : t('home.added', { name: form.name }),
        // Fields and image are two entries of the audit log, and this undoes one.
        undo:
          service && ((newImage && edited) || newMark)
            ? undefined
            : { action: !service ? 'service.create' : newImage ? 'service.image' : Object.keys(changed).join() === 'loginSet' ? 'service.login' : 'service.update', target: `service:${id}` },
      })
      ref.current?.close()
      onClose()
    } catch (e) {
      const code = e instanceof ApiError ? e.code : ''
      const reason = code === 'too_large' ? t('form.imageTooLarge') : code === 'bad_image' ? t('form.imageBad') : ''
      if (imageStep && fieldsSaved) setErr({ image: [t('form.imageNotSaved'), reason].filter(Boolean).join(' ') })
      else if (reason) setErr({ image: reason })
      else setErr({ form: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title') })
    } finally {
      setBusy(false)
    }
  }

  return (
    <dialog ref={ref} className="dialog dialog--wide" onClose={onClose} aria-labelledby="svc-title">
      <form onSubmit={submit} noValidate>
        <div className="dialog__body stack">
          <h2 id="svc-title">{service ? t('home.editService') : t('home.addService')}</h2>
          <div className="form-grid">
            <Field label={t('form.name')} error={err.name}>
              {(id, d) => <input id={id} aria-describedby={d} className="input" value={form.name} onChange={set('name')} autoFocus aria-invalid={!!err.name} />}
            </Field>
            <Field label={t('form.group')} hint={t('form.groupHint')}>
              {(id, d) => (
                <>
                  <input id={id} aria-describedby={d} className="input" list="groups" value={form.group} onChange={set('group')} />
                  <datalist id="groups">
                    {groups.map((g) => (
                      <option key={g} value={g} />
                    ))}
                  </datalist>
                </>
              )}
            </Field>
            <Field label={t('form.url')} error={err.url} className="span-2">
              {(id, d) => <input id={id} aria-describedby={d} className="input mono" inputMode="url" value={form.url} onChange={set('url')} aria-invalid={!!err.url} />}
            </Field>
            <Field label={t('form.icon')} hint={t('form.iconHint')}>
              {(id, d) => (
                <div className="row">
                  <ServiceIcon icon={form.icon} name={form.name || '?'} size="sm" />
                  <input id={id} aria-describedby={d} className="input" value={form.icon} onChange={set('icon')} placeholder="jellyfin" />
                </div>
              )}
            </Field>
            <Field label={t('form.description')}>
              {(id) => <input id={id} className="input" value={form.description} onChange={set('description')} />}
            </Field>
            <Field label={t('form.image')} hint={t('form.imageHint')} error={err.image} className="span-2">
              {(id, d) => (
                <div className="row">
                  {image && <ServiceIcon icon="" name="" image={image} />}
                  <label className="btn btn--sm import-file">
                    <ImageUp /> {image ? t('form.imageChange') : t('form.imageUpload')}
                    <input id={id} aria-describedby={d} aria-invalid={!!err.image} type="file" className="sr-only" accept=".svg,.png,.jpg,.jpeg,.webp" onChange={pick} />
                  </label>
                  {image && (
                    <button
                      type="button"
                      className="btn btn--ghost btn--sm"
                      onClick={() => {
                        setPicked(null)
                        setErr((prev) => ({ ...prev, image: '' }))
                      }}
                    >
                      {t('form.imageRemove')}
                    </button>
                  )}
                </div>
              )}
            </Field>
            <Field label={t('form.login')} hint={t('form.loginHint')} className={login === 'with' ? undefined : 'span-2'}>
              {(id, d) => (
                <select id={id} aria-describedby={d} className="select" value={login} onChange={(e) => {
                  setLogin(e.target.value as typeof login)
                  if (form.loginSet === 'none') setForm((f) => ({ ...f, loginSet: '' }))
                }}>
                  <option value="auto">{t('form.loginAuto')}</option>
                  <option value="with">{t('form.loginWith')}</option>
                  <option value="none">{t('form.loginNone')}</option>
                </select>
              )}
            </Field>
            {login === 'with' && (
              <Field label={t('form.loginName')} error={err.login}>
                {(id, d) => (
                  <>
                    <input id={id} aria-describedby={d} className="input" list="logins" maxLength={40} value={form.loginSet} onChange={set('loginSet')} placeholder="Authelia" aria-invalid={!!err.login} />
                    <datalist id="logins">
                      {['Authelia', 'Authentik', 'Keycloak', 'Pocket ID'].map((n) => (
                        <option key={n} value={n} />
                      ))}
                    </datalist>
                  </>
                )}
              </Field>
            )}
            {service && (
              <label className="row span-2" style={{ gap: 10, alignItems: 'flex-start' }}>
                <input type="checkbox" checked={handsOff ?? marked} onChange={(e) => setHandsOffForm(e.target.checked)} />
                <span>
                  {t('handsoff.action')}
                  <span className="field__hint" style={{ display: 'block' }}>{t('handsoff.hint')}</span>
                </span>
              </label>
            )}
            {!service && (
              <label className="row span-2" style={{ gap: 10 }}>
                <input type="checkbox" checked={form.createMonitor} onChange={set('createMonitor')} />
                <span>{t('home.alsoMonitor')}</span>
              </label>
            )}
          </div>
          {err.form && (
            <div className="callout" data-tone="error" role="alert">
              <AlertTriangle />
              {err.form}
            </div>
          )}
        </div>
        <div className="dialog__foot">
          <button type="button" className="btn btn--ghost" onClick={() => ref.current?.close()}>
            {t('action.cancel')}
          </button>
          <button className="btn btn--primary" disabled={busy} aria-busy={busy}>
            {service ? t('action.save') : t('home.addService')}
          </button>
        </div>
      </form>
    </dialog>
  )
}


