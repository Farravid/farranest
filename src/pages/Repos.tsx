import { useMemo, useState, type FormEvent } from 'react'
import { AlertTriangle, ArrowLeft, Database, Folder, FileText, Plus, RefreshCw, Stethoscope, Trash2 } from 'lucide-react'
import { act, api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Machine, Repo, RepoOp, ResticNode, ResticSnapshot } from '../api/types'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Fmt, type T } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useReadOnly, useSession } from '../session'
import { Kpi } from './Machines'

function checkStatus(op: RepoOp | null) {
  if (!op) return 'unknown' as const
  return op.state === 'running' ? ('maintenance' as const) : op.state === 'done' ? ('up' as const) : ('down' as const)
}

function checkLine(t: T, fmt: Fmt, op: RepoOp | null) {
  if (!op) return t('rp.neverChecked')
  if (op.state === 'running') return t('rp.checking', { when: fmt.rel(op.started) })
  return op.state === 'done' ? t('rp.checkOk', { when: fmt.rel(op.ended ?? op.started) }) : t('rp.checkFail', { when: fmt.rel(op.ended ?? op.started) })
}

/** The repositories, in the «Copias» filter of Tareas. */
export function ReposPanel() {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const q = useQuery<Repo[]>('/backups/repos')
  if (q.error || !q.data) return null
  return (
    <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
      <div className="panel__header">
        <h2 className="panel__title">{t('rp.title')}</h2>
        <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
          {t('rp.sub')}
        </span>
        {can('admin') && (
          <Link to="/repos/new" className="btn btn--sm" style={{ marginLeft: 'auto' }}>
            <Plus /> {t('rp.add')}
          </Link>
        )}
      </div>
      {q.data.length === 0 ? (
        <EmptyState icon={<Database />} title={t('rp.emptyTitle')} body={t('rp.emptyBody')} />
      ) : (
        <div className="jlist">
          {q.data.map((r) => (
            <div key={r.id} className="jrow" data-status={r.readError ? 'down' : checkStatus(r.check)}>
              <div className="jrow__main">
                <StatusDot status={r.readError ? 'down' : r.readAt ? checkStatus(r.check) : 'unknown'} />
                <div style={{ minWidth: 0 }}>
                  <Link to={`/repos/${r.id}`} className="jrow__name">
                    {r.name}
                  </Link>
                  <div className="jrow__meta">
                    {r.machineName} · <span className="mono">{r.url}</span>
                  </div>
                  <div className="jrow__line">{r.readError ? t('rp.readError', { e: r.readError }) : checkLine(t, fmt, r.check)}</div>
                </div>
              </div>
              <div className="jrow__last" style={{ alignItems: 'flex-start', textAlign: 'left' }}>
                <span>{r.lastSnapshot ? t('rp.lastSnap', { when: fmt.rel(r.lastSnapshot.time) }) : r.refreshing ? t('rp.reading') : '—'}</span>
                <span className="faint">{t('rp.nSnaps', { n: r.snapshots })}</span>
              </div>
              <div className="jrow__last">
                <span>{r.stats ? fmt.bytes(r.stats.totalSize) : '—'}</span>
                <span className="faint">{r.stats ? t('rp.ratio', { x: fmt.num(r.stats.compressionRatio) }) : ''}</span>
              </div>
            </div>
          ))}
        </div>
      )}
    </section>
  )
}

function Browser({ repo, snap }: { repo: Repo; snap: ResticSnapshot }) {
  const { t, fmt } = useI18n()
  const { lock } = useReadOnly()
  const { confirm, toast } = useFeedback()
  const [path, setPath] = useState(snap.paths[0] ?? '/')
  const [picked, setPicked] = useState<string[]>([])
  const q = useQuery<{ nodes: ResticNode[] }>(`/backups/repos/${repo.id}/ls?snapshot=${snap.id}&path=${encodeURIComponent(path)}`)
  const parts = path.split('/').filter(Boolean)
  const toggle = (p: string) => setPicked((x) => (x.includes(p) ? x.filter((y) => y !== p) : [...x, p]))
  const restore = async () => {
    if (!(await confirm({ title: t('rp.restoreTitle', { n: picked.length }), body: t('rp.restoreBody', { machine: repo.machineName }), action: t('rp.restore') }))) return
    try {
      await act(`/backups/repos/${repo.id}/restore`, { snapshot: snap.id, include: picked })
      toast({ text: t('rp.restoreStarted') })
      setPicked([])
      invalidate(`/backups/repos/${repo.id}`)
    } catch (e) {
      toast({ text: e instanceof ApiError ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
  return (
    <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
      <div className="panel__header" style={{ flexWrap: 'wrap' }}>
        <h2 className="panel__title">{t('rp.browse', { when: fmt.dateTime(snap.time) })}</h2>
        <span className="crumbs mono">
          <button className="linklike" onClick={() => setPath('/')}>
            /
          </button>
          {parts.map((p, i) => (
            <span key={i}>
              <button className="linklike" onClick={() => setPath('/' + parts.slice(0, i + 1).join('/'))}>
                {p}
              </button>
              /
            </span>
          ))}
        </span>
        <button className="btn btn--sm btn--primary" style={{ marginLeft: 'auto' }} disabled={picked.length === 0} onClick={restore} {...lock}>
          {t('rp.restoreN', { n: picked.length })}
        </button>
      </div>
      {q.error ? (
        <ErrorState error={q.error} onRetry={q.reload} />
      ) : !q.data ? (
        <div className="panel__body">
          <Skeleton h={160} />
        </div>
      ) : q.data.nodes.length === 0 ? (
        <EmptyState icon={<Folder />} title={t('rp.emptyDir')} body="" />
      ) : (
        <div className="jlist">
          {q.data.nodes.map((n) => (
            <label key={n.path} className="lsrow">
              <input type="checkbox" checked={picked.includes(n.path)} onChange={() => toggle(n.path)} aria-label={n.name} />
              {n.type === 'dir' ? <Folder size={16} className="faint" /> : <FileText size={16} className="faint" />}
              {n.type === 'dir' ? (
                <button type="button" className="linklike mono truncate" onClick={() => setPath(n.path)}>
                  {n.name}/
                </button>
              ) : (
                <span className="mono truncate">{n.name}</span>
              )}
              <span className="faint num">{n.type === 'dir' ? '' : fmt.bytes(n.size)}</span>
              <span className="faint num">{n.mtime ? fmt.dateTime(n.mtime) : ''}</span>
            </label>
          ))}
        </div>
      )}
    </section>
  )
}

export function RepoPage({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { confirm, toast } = useFeedback()
  const q = useQuery<Repo>(`/backups/repos/${id}`)
  const snaps = useQuery<ResticSnapshot[]>(`/backups/repos/${id}/snapshots`)
  const [open, setOpen] = useState<ResticSnapshot | null>(null)
  const [all, setAll] = useState(false)
  const back = (
    <Link to="/tasks?f=backup" className="back-link">
      <ArrowLeft /> {t('nav.backups')}
    </Link>
  )
  if (q.error) return <div className="page">{back}<ErrorState error={q.error} onRetry={q.reload} /></div>
  const r = q.data
  if (!r)
    return (
      <div className="page" aria-busy="true">
        {back}
        <Skeleton h={320} r={14} />
      </div>
    )
  const run = async (what: 'refresh' | 'check') => {
    if (what === 'check' && !(await confirm({ title: t('rp.doctorTitle'), body: t('rp.doctorBody'), action: t('rp.doctor') }))) return
    try {
      await act(`/backups/repos/${r.id}/${what}`, what === 'check' ? { unlock: true } : {})
      toast({ text: what === 'check' ? t('rp.doctorStarted') : t('rp.refreshStarted') })
      q.reload()
    } catch (e) {
      toast({ text: e instanceof ApiError ? e.message : t('error.generic.title'), tone: 'error' })
    }
  }
  const remove = async () => {
    if (!(await confirm({ title: t('rp.removeTitle', { name: r.name }), body: t('rp.removeBody'), action: t('rp.remove'), danger: true }))) return
    await api.del(`/backups/repos/${r.id}`)
    invalidate('/backups/repos')
    navigate('/tasks?f=backup')
  }
  const list = snaps.data ?? []
  const shown = all ? list : list.slice(0, 15)
  const st = r.stats
  return (
    <div className="page" style={{ maxWidth: 1080 }}>
      {back}
      <PageHeader
        title={r.name}
        sub={
          <span>
            {r.machineName} · <span className="mono">{r.url}</span>
          </span>
        }
        actions={
          can('admin') && (
            <>
              <button className="btn" onClick={() => run('refresh')} disabled={r.refreshing} aria-busy={r.refreshing} {...lock}>
                <RefreshCw /> {r.refreshing ? t('rp.reading') : t('rp.refresh')}
              </button>
              <button className="btn" onClick={() => run('check')} disabled={r.check?.state === 'running'} {...lock}>
                <Stethoscope /> {t('rp.doctor')}
              </button>
            </>
          )
        }
      />
      {r.readError && (
        <div className="explain" data-status="down">
          <AlertTriangle />
          <div>{t('rp.readError', { e: r.readError })}</div>
        </div>
      )}
      <div className="kpis">
        <Kpi label={t('rp.k.snaps')} value={String(r.snapshots)} sub={r.lastSnapshot ? t('rp.lastSnap', { when: fmt.rel(r.lastSnapshot.time) }) : '—'} />
        <Kpi label={t('rp.k.size')} value={st ? fmt.bytes(st.totalSize) : '—'} sub={t('rp.k.sizeSub')} />
        <Kpi label={t('rp.k.ratio')} value={st ? `${fmt.num(st.compressionRatio)}×` : '—'} sub={st ? t('rp.k.ratioSub', { b: fmt.bytes(st.totalUncompressedSize) }) : ''} />
        <Kpi label={t('rp.k.check')} value={r.check ? t(`rp.state.${r.check.state}` as 'rp.state.done') : '—'} sub={checkLine(t, fmt, r.check)} />
      </div>
      {st && st.totalUncompressedSize > 0 && (
        <section className="panel panel__body" style={{ marginBottom: 'var(--s-4)' }}>
          <div style={{ fontSize: 'var(--text-sm)', marginBottom: 'var(--s-2)' }}>{t('rp.barText', { data: fmt.bytes(st.totalUncompressedSize), n: r.snapshots })}</div>
          <div className="cbar" role="img" aria-label={t('rp.barAria', { disk: fmt.bytes(st.totalSize), data: fmt.bytes(st.totalUncompressedSize) })}>
            <div className="cbar__fill" style={{ transform: `scaleX(${Math.min(1, st.totalSize / st.totalUncompressedSize)})` }} />
          </div>
          <div className="row faint num" style={{ justifyContent: 'space-between', fontSize: 'var(--text-xs)', marginTop: 'var(--s-1)' }}>
            <span>{t('rp.onDisk', { b: fmt.bytes(st.totalSize) })}</span>
            <span>{t('rp.saved', { b: fmt.bytes(Math.max(0, st.totalUncompressedSize - st.totalSize)) })}</span>
          </div>
        </section>
      )}
      {r.check?.state === 'failed' && (
        <div className="explain" data-status="down">
          <AlertTriangle />
          <div>
            <div>{r.check.error}</div>
            {r.check.check?.output && <pre className="code-block" style={{ marginTop: 'var(--s-2)', whiteSpace: 'pre-wrap' }}>{r.check.check.output}</pre>}
          </div>
        </div>
      )}
      {open && <Browser key={open.id} repo={r} snap={open} />}
      <section className="panel table-wrap" style={{ marginBottom: 'var(--s-4)' }}>
        <div className="panel__header">
          <h2 className="panel__title">{t('rp.snapsTitle')}</h2>
          {r.readAt && (
            <span className="faint" style={{ fontSize: 'var(--text-sm)' }}>
              {t('rp.readAt', { when: fmt.rel(r.readAt) })}
            </span>
          )}
        </div>
        {snaps.data && list.length === 0 ? (
          <EmptyState icon={<Database />} title={r.refreshing ? t('rp.reading') : t('rp.noSnaps')} body="" />
        ) : (
          <table className="table">
            <thead>
              <tr>
                <th>{t('rp.col.when')}</th>
                <th>{t('rp.col.what')}</th>
                <th style={{ textAlign: 'right' }}>{t('rp.col.files')}</th>
                <th style={{ textAlign: 'right' }}>{t('rp.col.added')}</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {shown.map((s) => (
                <tr key={s.id}>
                  <td className="num" style={{ whiteSpace: 'nowrap' }}>
                    {fmt.dateTime(s.time)}
                    <div className="faint mono" style={{ fontSize: 'var(--text-xs)' }}>
                      {s.shortId} · {s.hostname}
                    </div>
                  </td>
                  <td style={{ overflowWrap: 'anywhere' }}>
                    <span className="mono" style={{ fontSize: 'var(--text-xs)' }}>
                      {s.paths.join(' ')}
                    </span>
                    {s.tags && s.tags.length > 0 && <div className="faint" style={{ fontSize: 'var(--text-xs)' }}>{s.tags.join(', ')}</div>}
                  </td>
                  <td className="num" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                    {s.summary ? fmt.int(s.summary.totalFiles) : '—'}
                  </td>
                  <td className="num" style={{ textAlign: 'right', whiteSpace: 'nowrap' }}>
                    {s.summary ? fmt.bytes(s.summary.dataAdded) : '—'}
                  </td>
                  <td style={{ textAlign: 'right' }}>
                    {can('admin') && (
                      <button className="btn btn--sm btn--ghost" onClick={() => setOpen(open?.id === s.id ? null : s)} aria-expanded={open?.id === s.id}>
                        {t('rp.explore')}
                      </button>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
        {list.length > shown.length && (
          <div className="panel__foot">
            <button className="btn btn--sm btn--ghost" onClick={() => setAll(true)}>
              {t('bk.showAll', { n: list.length })}
            </button>
          </div>
        )}
      </section>
      {r.restores.length > 0 && (
        <section className="panel" style={{ marginBottom: 'var(--s-4)' }}>
          <div className="panel__header">
            <h2 className="panel__title">{t('rp.restores')}</h2>
          </div>
          <div className="jlist">
            {r.restores.map((op) => (
              <div key={op.id} className="rvrow">
                <span className="badge" data-status={op.state === 'done' ? 'up' : op.state === 'failed' ? 'down' : 'maintenance'}>
                  {t(`rp.state.${op.state}` as 'rp.state.done')}
                </span>
                <div style={{ minWidth: 0 }}>
                  <div className="rvrow__phase">
                    {fmt.dateTime(op.started)} · {op.by}
                  </div>
                  <div className="mono" style={{ fontSize: 'var(--text-xs)', overflowWrap: 'anywhere' }}>
                    {(op.args?.include ?? []).join(' ')}
                  </div>
                  {op.restore && <div>{t('rp.restoredTo', { target: op.restore.target, n: op.restore.files, b: fmt.bytes(op.restore.bytes) })}</div>}
                  {op.error && <div style={{ color: 'var(--down)' }}>{op.error}</div>}
                </div>
              </div>
            ))}
          </div>
        </section>
      )}
      {can('admin') && (
        <button className="btn btn--ghost" onClick={remove}>
          <Trash2 /> {t('rp.remove')}
        </button>
      )}
    </div>
  )
}

export function RepoNewPage() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const machines = useQuery<Machine[]>('/machines')
  const linux = useMemo(() => (machines.data ?? []).filter((m) => m.os === 'linux' && m.status !== 'pending'), [machines.data])
  const [f, setF] = useState({ machineId: 0, name: '', url: '', passwordFile: '/root/.restic/pass', lock: '', options: '' })
  const [err, setErr] = useState('')
  const mid = f.machineId || linux[0]?.id || 0
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    try {
      const r = await api.post<Repo>('/backups/repos', { ...f, machineId: mid, options: f.options.split(/\n|,(?=\s*(?:rclone|sftp)\.)/).map((s) => s.trim()).filter(Boolean) })
      invalidate('/backups/repos')
      toast({ text: t('rp.added') })
      navigate(`/repos/${r.id}`)
    } catch (x) {
      setErr(x instanceof ApiError ? x.message : String(x))
    }
  }
  return (
    <div className="page" style={{ maxWidth: 760 }}>
      <Link to="/tasks?f=backup" className="back-link">
        <ArrowLeft /> {t('nav.backups')}
      </Link>
      <PageHeader title={t('rp.add')} sub={t('rp.addSub')} />
      <form className="panel panel__body" onSubmit={save}>
        <div className="form-grid">
          <Field label={t('tk.machine')}>
            {(fid) => (
              <select id={fid} className="select" value={mid} onChange={(e) => setF({ ...f, machineId: Number(e.target.value) })}>
                {linux.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.name}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label={t('rp.f.name')}>{(fid) => <input id={fid} className="input" value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} required maxLength={80} />}</Field>
          <Field label={t('rp.f.url')} hint={t('rp.f.urlHint')} className="span-2">
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.url} onChange={(e) => setF({ ...f, url: e.target.value.trim() })} placeholder="rclone:cloud:backups/host" required />}
          </Field>
          <Field label={t('rp.f.pass')} hint={t('rp.f.passHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.passwordFile} onChange={(e) => setF({ ...f, passwordFile: e.target.value.trim() })} required />}
          </Field>
          <Field label={t('rp.f.lock')} hint={t('rp.f.lockHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.lock} placeholder="/run/lock/restic-cloud.lock" onChange={(e) => setF({ ...f, lock: e.target.value.trim() })} />}
          </Field>
          <Field label={t('rp.f.options')} hint={t('rp.f.optionsHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.options} placeholder="rclone.connections=2" onChange={(e) => setF({ ...f, options: e.target.value })} />}
          </Field>
        </div>
        {err && (
          <div className="field__error" role="alert" style={{ marginTop: 'var(--s-3)' }}>
            {err}
          </div>
        )}
        <div className="row" style={{ justifyContent: 'flex-end', marginTop: 'var(--s-4)' }}>
          <button type="submit" className="btn btn--primary">
            {t('rp.add')}
          </button>
        </div>
      </form>
    </div>
  )
}
