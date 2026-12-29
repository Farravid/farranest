import { X } from 'lucide-react'
import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate } from '../api/store'
import type { AuditEntry } from '../api/types'
import { useI18n } from '../i18n'
import { ChunkError } from '../lib/chunk'
import { errText } from '../lib/errText'
import { writeClipboard } from '../lib/clipboard'
import { Link } from '../lib/router'
import { undoEntry, type Undo } from '../lib/undoEntry'

interface ConfirmOpts {
  title: string
  body: ReactNode
  action: string
  danger?: boolean
}
interface ToastOpts {
  text: string
  tone?: 'info' | 'error'
  /** Offer "Undo": reverts the newest undoable audit entry of this change (the one just made). */
  undo?: Undo
  /** A way to where it can be taken back, when there is no single entry to undo. */
  link?: { to: string; label: string }
  /** Offer to reload the page, for the person to choose when: it loses what they were writing. */
  reload?: boolean
}
interface Ctx {
  confirm: (o: ConfirmOpts) => Promise<boolean>
  toast: (o: ToastOpts) => void
  /** Tells that something shown over the page, or its language, failed to load or to show. */
  failed: (err: unknown) => void
}
const FeedbackCtx = createContext<Ctx | null>(null)

interface ToastItem extends ToastOpts {
  id: number
}

export function FeedbackProvider({ children }: { children: ReactNode }) {
  const { t, failure } = useI18n()
  const dialog = useRef<HTMLDialogElement>(null)
  const [opts, setOpts] = useState<ConfirmOpts | null>(null)
  const resolver = useRef<(v: boolean) => void>(undefined)
  const [toasts, setToasts] = useState<ToastItem[]>([])
  const seq = useRef(0)

  const confirm = useCallback((o: ConfirmOpts) => {
    setOpts(o)
    return new Promise<boolean>((res) => (resolver.current = res))
  }, [])

  useEffect(() => {
    if (opts && !dialog.current?.open) dialog.current?.showModal()
  }, [opts])

  // The browser's Back changes the page under the dialog: its question is gone.
  useEffect(() => {
    if (!opts) return
    const leave = () => close(false)
    window.addEventListener('hashchange', leave)
    return () => window.removeEventListener('hashchange', leave)
  }, [opts])

  const close = (v: boolean) => {
    dialog.current?.close()
    resolver.current?.(v)
    setOpts(null)
  }

  const dismiss = (id: number) => setToasts((ts) => ts.filter((x) => x.id !== id))

  const toast = useCallback((o: ToastOpts) => {
    const id = ++seq.current
    setToasts((ts) => [...ts.slice(-2), { ...o, id }])
    window.setTimeout(() => dismiss(id), o.undo || o.link || o.reload ? 8000 : 5000)
  }, [])

  const failed = (err: unknown) => {
    if (!(err instanceof ChunkError)) toast({ text: errText(err, t), tone: 'error' })
    else if (err.offline) toast({ text: t('error.network.title'), tone: 'error' })
    else toast({ text: t('error.part'), tone: 'error', reload: true })
  }
  useEffect(() => {
    if (failure) failed(failure)
  }, [failure])

  const undo = async (item: ToastItem) => {
    dismiss(item.id)
    try {
      const entries = await api.get<AuditEntry[]>('/audit?limit=20')
      const hit = undoEntry(entries, item.undo!)
      if (!hit) throw new Error('none')
      await api.post(`/audit/${hit.id}/undo`)
      ;['/services', '/monitors', '/ignored', '/maintenance', '/settings', '/audit', '/uptime'].forEach((k) => invalidate(k))
      toast({ text: t('toast.undone') })
    } catch (err) {
      toast({ text: err instanceof ApiError && ['superseded', 'undo_failed'].includes(err.code) ? err.message : t('toast.undoFailed'), tone: 'error' })
    }
  }

  return (
    <FeedbackCtx.Provider value={{ confirm, toast, failed }}>
      {children}
      <dialog ref={dialog} className="dialog" onCancel={(e) => (e.preventDefault(), close(false))} aria-labelledby="confirm-title">
        {opts && (
          <>
            <div className="dialog__body">
              <h2 id="confirm-title">{opts.title}</h2>
              <div className="dialog__text">{opts.body}</div>
            </div>
            <div className="dialog__foot">
              <button className="btn btn--ghost" onClick={() => close(false)}>
                {t('action.cancel')}
              </button>
              <button className={`btn ${opts.danger ? 'btn--danger' : 'btn--primary'}`} onClick={() => close(true)} autoFocus>
                {opts.action}
              </button>
            </div>
          </>
        )}
      </dialog>
      <div className="toasts" aria-live="polite">
        {toasts.map((item) => (
          <div key={item.id} className="toast" data-tone={item.tone} role={item.tone === 'error' ? 'alert' : 'status'}>
            <span className="toast__text">{item.text}</span>
            {item.undo && (
              <button className="btn btn--sm" onClick={() => undo(item)}>
                {t('action.undo')}
              </button>
            )}
            {item.reload && (
              <button className="btn btn--sm" onClick={() => location.reload()}>
                {t('action.reload')}
              </button>
            )}
            {item.link && (
              <Link className="btn btn--sm" to={item.link.to} onClick={() => dismiss(item.id)}>
                {item.link.label}
              </Link>
            )}
            <button className="icon-btn" aria-label={t('action.close')} onClick={() => dismiss(item.id)}>
              <X />
            </button>
          </div>
        ))}
      </div>
    </FeedbackCtx.Provider>
  )
}

export function useFeedback() {
  const c = useContext(FeedbackCtx)
  if (!c) throw new Error('FeedbackProvider missing')
  return c
}

/** Copies a text and says whether it worked. */
export function useCopy() {
  const { t } = useI18n()
  const { toast } = useFeedback()
  return async (text: string) => {
    if (await writeClipboard(text)) toast({ text: t('action.copied') })
    else toast({ text: t('action.copyFailed'), tone: 'error' })
  }
}
