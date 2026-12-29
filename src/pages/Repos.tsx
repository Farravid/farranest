import { useMemo, useState, type FormEvent } from 'react'
import { AlertTriangle, ArrowLeft, Copy, Database, Folder, FileText, RefreshCw, Stethoscope, Trash2 } from 'lucide-react'
import { act, api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { Machine, Repo, RepoOp, ResticNode, ResticSnapshot } from '../api/types'
import { useCopy, useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Field, PageHeader, Segmented, Skeleton, StatusDot } from '../components/ui'
import { useI18n, type Fmt, type T } from '../i18n'
import { Link, navigate } from '../lib/router'
import { useReadOnly, useSession } from '../session'

function checkStatus(op: RepoOp | null) {
  if (!op) return 'unknown' as const
  return op.state === 'running' ? ('maintenance' as const) : op.state === 'done' ? ('up' as const) : ('down' as const)
}

function checkLine(t: T, fmt: Fmt, op: RepoOp | null) {
  if (!op) return t('rp.neverChecked')
  if (op.state === 'running') return t('rp.checking', { when: fmt.rel(op.started) })
  return op.state === 'done' ? t('rp.checkOk', { when: fmt.rel(op.ended ?? op.started) }) : t('rp.checkFail', { when: fmt.rel(op.ended ?? op.started) })
}

/** The restic repositories, under the Backups list. */
export function ReposPanel() {
  const { t, fmt } = useI18n()
  const q = useQuery<Repo[]>('/backups/repos')
  if (q.error || !q.data) return null
  return (
    <section className="ax-section" aria-labelledby="ax-repos">
      <div className="ax-section__head">
        <h2 className="ax-section__title" id="ax-repos">
          {t('rp.title')}
        </h2>
        <span className="faint">{t('rp.sub')}</span>
      </div>
      {q.data.length === 0 ? (
        <div className="panel">
          <EmptyState icon={<Database />} title={t('rp.emptyTitle')} body={t('rp.emptyBody')} />
        </div>
      ) : (
        <div className="table-wrap">
          <table className="table ax-table">
            <thead>
              <tr>
                <th>{t('ax.col.repo')}</th>
                <th className="ax-hide-sm">{t('tk.machine')}</th>
                <th className="ax-hide-sm">{t('ax.col.where')}</th>
                <th>{t('ax.col.lastSnap')}</th>
                <th data-align="end">{t('rp.k.snaps')}</th>
                <th data-align="end" className="ax-hide-sm">{t('rp.k.size')}</th>
                <th className="ax-hide-sm">{t('rp.k.check')}</th>
              </tr>
            </thead>
            <tbody>
              {q.data.map((r) => {
                const st = r.readError ? 'down' : r.readAt ? checkStatus(r.check) : 'unknown'
                return (
                  <tr key={r.id} data-status={st}>
                    <td className="ax-name">
                      <StatusDot status={st} />
                      <Link to={`/automation/backups/repos/${r.id}`} className="truncate">
                        {r.name}
                      </Link>
                      {r.readError && (
                        <span className="ax-reason truncate" data-tone="down" title={r.readError}>
                          {r.readError}
                        </span>
                      )}
                    </td>
                    <td className="muted ax-hide-sm">{r.machineName}</td>
                    <td className="ax-hide-sm ax-url">
                      <span className="mono truncate" title={r.url}>
                        {r.url}
                      </span>
                    </td>
                    <td className="ax-nowrap">{r.lastSnapshot ? fmt.rel(r.lastSnapshot.time) : r.refreshing ? t('rp.reading') : '—'}</td>
                    <td className="num">{r.snapshots}</td>
                    <td className="num ax-hide-sm">{r.stats ? fmt.bytes(r.stats.totalSize) : '—'}</td>
                    <td className="ax-nowrap ax-hide-sm" data-tone={r.check?.state === 'failed' ? 'down' : undefined}>
                      {checkLine(t, fmt, r.check)}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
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
  const q = useQuery<{ nodes: ResticNode[]; truncated?: boolean }>(`/backups/repos/${repo.id}/ls?snapshot=${snap.id}&path=${encodeURIComponent(path)}`)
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
      {q.data?.truncated && <div className="panel__foot faint">{t('rp.truncated', { n: fmt.int(q.data.nodes.length) })}</div>}
    </section>
  )
}

export function RepoPage({ id }: { id: number }) {
  const { t, fmt } = useI18n()
  const { can } = useSession()
  const { lock } = useReadOnly()
  const { confirm, toast, failed } = useFeedback()
  const q = useQuery<Repo>(`/backups/repos/${id}`)
  const snaps = useQuery<ResticSnapshot[]>(`/backups/repos/${id}/snapshots`)
  const [open, setOpen] = useState<ResticSnapshot | null>(null)
  const [all, setAll] = useState(false)
  const back = (
    <Link to="/automation/backups" className="back-link">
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
    try {
      await api.del(`/backups/repos/${r.id}`)
    } catch (err) {
      return failed(err)
    }
    invalidate('/backups/repos')
    navigate('/automation/backups')
  }
  const list = snaps.data ?? []
  const shown = all ? list : list.slice(0, 15)
  // A column with one value in every snapshot moves to the facts above the table.
  const one = (v: (s: ResticSnapshot) => string) => (list.length > 1 && list.every((s) => v(s) === v(list[0])) ? v(list[0]) : null)
  const oneHost = one((s) => s.hostname)
  const onePaths = one((s) => s.paths.join(' '))
  const oneTags = one((s) => (s.tags ?? []).join(', '))
  const st = r.stats
  return (
    <div className="page">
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
      <dl className="ax-facts">
        <div>
          <dt>{t('rp.k.snaps')}</dt>
          <dd>
            <span className="num">{r.snapshots}</span>
            {r.lastSnapshot && <span className="faint"> · {t('rp.lastSnap', { when: fmt.rel(r.lastSnapshot.time) })}</span>}
          </dd>
        </div>
        <div>
          <dt>{t('rp.k.size')}</dt>
          <dd className="num">{st ? fmt.bytes(st.totalSize) : '—'}</dd>
        </div>
        <div>
          <dt>{t('rp.k.ratio')}</dt>
          <dd className="num">{st ? `${fmt.num(st.compressionRatio)}×` : '—'}</dd>
        </div>
        <div>
          <dt>{t('rp.k.check')}</dt>
          <dd data-tone={r.check?.state === 'failed' ? 'down' : undefined}>{checkLine(t, fmt, r.check)}</dd>
        </div>
        {oneHost && oneHost !== r.machineName && (
          <div>
            <dt>{t('ax.col.host')}</dt>
            <dd>{oneHost}</dd>
          </div>
        )}
        {onePaths && (
          <div>
            <dt>{t('rp.col.what')}</dt>
            <dd className="mono">{onePaths}</dd>
          </div>
        )}
        {oneTags && (
          <div>
            <dt>{t('ax.col.tags')}</dt>
            <dd>{oneTags}</dd>
          </div>
        )}
        {r.readAt && (
          <div>
            <dt>{t('ax.readAt')}</dt>
            <dd>{fmt.rel(r.readAt)}</dd>
          </div>
        )}
      </dl>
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
      <section className="ax-section" aria-labelledby="ax-snaps">
        <div className="ax-section__head">
          <h2 className="ax-section__title" id="ax-snaps">
            {t('rp.snapsTitle')}
          </h2>
          {snaps.data && <span className="faint num">{list.length}</span>}
        </div>
        {snaps.error ? (
          <ErrorState error={snaps.error} onRetry={snaps.reload} />
        ) : !snaps.data ? (
          <Skeleton h={160} r={10} />
        ) : list.length === 0 ? (
          <div className="panel">
            <EmptyState icon={<Database />} title={r.refreshing ? t('rp.reading') : t('rp.noSnaps')} body="" />
          </div>
        ) : (
          <div className="table-wrap">
            <table className="table ax-table">
              <thead>
                <tr>
                  <th>{t('rp.col.when')}</th>
                  <th className="ax-hide-sm">{t('ax.col.id')}</th>
                  {oneHost == null && <th className="ax-hide-sm">{t('ax.col.host')}</th>}
                  {onePaths == null && <th>{t('rp.col.what')}</th>}
                  {oneTags == null && <th className="ax-hide-sm">{t('ax.col.tags')}</th>}
                  <th data-align="end" className="ax-hide-sm">{t('rp.col.files')}</th>
                  <th data-align="end">{t('rp.col.added')}</th>
                  {can('admin') && <th />}
                </tr>
              </thead>
              <tbody>
                {shown.map((s) => (
                  <tr key={s.id} aria-selected={open?.id === s.id || undefined}>
                    <td className="mono ax-nowrap ax-small">{fmt.dateTime(s.time)}</td>
                    <td className="mono faint ax-hide-sm">{s.shortId}</td>
                    {oneHost == null && <td className="muted ax-hide-sm">{s.hostname}</td>}
                    {onePaths == null && (
                      <td className="ax-url">
                        <span className="mono truncate" title={s.paths.join(' ')}>
                          {s.paths.join(' ')}
                        </span>
                      </td>
                    )}
                    {oneTags == null && <td className="muted ax-hide-sm">{(s.tags ?? []).join(', ')}</td>}
                    <td className="num ax-hide-sm">{s.summary ? fmt.int(s.summary.totalFiles) : '—'}</td>
                    <td className="num">{s.summary ? fmt.bytes(s.summary.dataAdded) : '—'}</td>
                    {can('admin') && (
                      <td data-align="end">
                        <button className="btn btn--sm btn--ghost" onClick={() => setOpen(open?.id === s.id ? null : s)} aria-expanded={open?.id === s.id}>
                          {t('rp.explore')}
                        </button>
                      </td>
                    )}
                  </tr>
                ))}
              </tbody>
            </table>
            {list.length > shown.length && (
              <div className="ax-more">
                <button className="btn btn--sm btn--ghost" onClick={() => setAll(true)}>
                  {t('bk.showAll', { n: list.length })}
                </button>
              </div>
            )}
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

/** Makes the password file without ever replacing one (set -C), and prints it to be saved. */
export function passwordCommand(file: string): string | null {
  if (!/^(\/[A-Za-z0-9_.-]+)+$/.test(file) || file.includes('..')) return null
  const dir = file.slice(0, file.lastIndexOf('/')) || '/'
  return `sudo sh -c 'umask 077; set -C; mkdir -p ${dir}; head -c 32 /dev/urandom | base64 > ${file}; cat ${file}'`
}

export function RepoNewPage() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const copy = useCopy()
  const machines = useQuery<Machine[]>('/machines')
  const linux = useMemo(() => (machines.data ?? []).filter((m) => m.os === 'linux' && m.status !== 'pending'), [machines.data])
  const [f, setF] = useState({ machineId: 0, name: '', url: '', passwordFile: '/root/.restic/pass', lock: '', options: '' })
  const [err, setErr] = useState('')
  const [mode, setMode] = useState<'existing' | 'new'>('existing')
  const [saved, setSaved] = useState(false)
  const [busy, setBusy] = useState(false)
  const create = mode === 'new'
  const keyCmd = passwordCommand(f.passwordFile)
  const mid = f.machineId || linux[0]?.id || 0
  const save = async (e: FormEvent) => {
    e.preventDefault()
    setErr('')
    setBusy(true)
    try {
      const r = await api.post<Repo>(create ? '/backups/repos/init' : '/backups/repos', { ...f, machineId: mid, ...(create && { passwordSaved: saved }), options: f.options.split(/\n|,(?=\s*(?:rclone|sftp)\.)/).map((s) => s.trim()).filter(Boolean) })
      invalidate('/backups/repos')
      toast({ text: create ? t('rp.created') : t('rp.added') })
      navigate(`/automation/backups/repos/${r.id}`)
    } catch (x) {
      setErr(x instanceof ApiError ? x.message : String(x))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="page ax-narrow">
      <Link to="/automation/backups" className="back-link">
        <ArrowLeft /> {t('nav.backups')}
      </Link>
      <PageHeader title={t('rp.add')} sub={t('rp.addSub')} />
      <form className="panel panel__body" onSubmit={save}>
        <div className="row" style={{ marginBottom: 'var(--s-4)' }}>
          <Segmented<'existing' | 'new'>
            label={t('rp.f.mode')}
            value={mode}
            onChange={(m) => {
              setMode(m)
              setErr('')
            }}
            options={[
              { value: 'existing', label: t('rp.mode.existing') },
              { value: 'new', label: t('rp.mode.new') },
            ]}
          />
        </div>
        <div className="form-grid">
          <Field label={t('tk.machine')}>
            {(fid) => (
              <select id={fid} className="select" value={mid} onChange={(e) => (setF({ ...f, machineId: Number(e.target.value) }), setSaved(false))}>
                {linux.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.name}
                  </option>
                ))}
              </select>
            )}
          </Field>
          <Field label={t('rp.f.name')}>{(fid) => <input id={fid} className="input" value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} required maxLength={80} />}</Field>
          <Field label={t('rp.f.url')} hint={create ? t('rp.f.urlHintNew') : t('rp.f.urlHint')} className="span-2">
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.url} onChange={(e) => setF({ ...f, url: e.target.value.trim() })} placeholder="rclone:cloud:backups/host" required />}
          </Field>
          <Field label={t('rp.f.pass')} hint={t('rp.f.passHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.passwordFile} onChange={(e) => (setF({ ...f, passwordFile: e.target.value.trim() }), setSaved(false))} required />}
          </Field>
          <Field label={t('rp.f.lock')} hint={t('rp.f.lockHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.lock} placeholder="/run/lock/restic-cloud.lock" onChange={(e) => setF({ ...f, lock: e.target.value.trim() })} />}
          </Field>
          <Field label={t('rp.f.options')} hint={t('rp.f.optionsHint')}>
            {(fid, d) => <input id={fid} aria-describedby={d} className="input mono" value={f.options} placeholder="rclone.connections=2" onChange={(e) => setF({ ...f, options: e.target.value })} />}
          </Field>
          {create && (
            <div className="callout span-2" data-tone="warn">
              <AlertTriangle />
              <div className="stack" style={{ minWidth: 0, flex: 1 }}>
                <strong>{t('rp.key.title')}</strong>
                <span>{t('rp.key.body')}</span>
                {keyCmd && (
                  <>
                    <span>{t('rp.key.cmd')}</span>
                    <pre className="code-block" style={{ whiteSpace: 'pre-wrap', wordBreak: 'break-word', margin: 0 }}>
                      {keyCmd}
                    </pre>
                    <div className="row">
                      <button
                        type="button"
                        className="btn btn--sm"
                        onClick={() => copy(keyCmd)}
                      >
                        <Copy /> {t('action.copy')}
                      </button>
                    </div>
                  </>
                )}
                <label className="row" style={{ alignItems: 'flex-start', flexWrap: 'nowrap' }}>
                  <input type="checkbox" checked={saved} onChange={(e) => setSaved(e.target.checked)} required style={{ marginTop: 3 }} />
                  <span>{t('rp.key.saved')}</span>
                </label>
              </div>
            </div>
          )}
        </div>
        {err && (
          <div className="field__error" role="alert" style={{ marginTop: 'var(--s-3)' }}>
            {err}
          </div>
        )}
        <div className="row" style={{ justifyContent: 'flex-end', marginTop: 'var(--s-4)' }}>
          {busy && create && (
            <span className="faint" role="status">
              {t('rp.creatingHint')}
            </span>
          )}
          <button type="submit" className="btn btn--primary" disabled={busy} aria-busy={busy}>
            {create ? (busy ? t('rp.creating') : t('rp.create')) : t('rp.add')}
          </button>
        </div>
      </form>
    </div>
  )
}
