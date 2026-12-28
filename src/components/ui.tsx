import { AlertTriangle, Lock, RotateCw } from 'lucide-react'
import { useEffect, useId, useLayoutEffect, useRef, useState, type InputHTMLAttributes, type ReactNode } from 'react'
import type { ApiError } from '../api/client'
import type { Service, Status } from '../api/types'
import { useI18n, type Key } from '../i18n'
import { splitRich } from '../lib/rich'

/** Text from a translated string, with its `<code>…</code>` parts in mono. */
export function Rich({ text }: { text: string }) {
  return (
    <>
      {splitRich(text).map((p, i) => (p.code ? <code key={i} className="mono">{p.text}</code> : p.text))}
    </>
  )
}

export function StatusDot({ status, flash }: { status: Status; flash?: boolean }) {
  const { t } = useI18n()
  return <span className="dot" data-status={status} data-flash={flash || undefined} role="img" aria-label={t(`status.${status}` as Key)} />
}

/** Dot that flashes once when its status changes (the one authored motion moment). */
export function LiveDot({ status }: { status: Status }) {
  const prev = useRef(status)
  const [flash, setFlash] = useState(false)
  useEffect(() => {
    if (prev.current !== status) {
      prev.current = status
      setFlash(true)
      const id = window.setTimeout(() => setFlash(false), 1900)
      return () => window.clearTimeout(id)
    }
  }, [status])
  return <StatusDot status={status} flash={flash} />
}

export function StatusBadge({ status }: { status: Status }) {
  const { t } = useI18n()
  return (
    <span className="badge" data-status={status}>
      <span className="dot" data-status={status} aria-hidden="true" />
      {t(`status.${status}` as Key)}
    </span>
  )
}

/** Next to a service's name: the reverse proxy or the app itself asks for a sign-in. */
export function LoginMark({ login }: { login: Service['login'] }) {
  const { t } = useI18n()
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState({ top: 0, left: 0 })
  const btn = useRef<HTMLButtonElement>(null)
  const tip = useRef<HTMLSpanElement>(null)

  useLayoutEffect(() => {
    if (!open || !btn.current || !tip.current) return
    const r = btn.current.getBoundingClientRect()
    const b = tip.current.getBoundingClientRect()
    const top = r.top - b.height - 4 < 8 ? r.bottom + 4 : r.top - b.height - 4
    setPos({ top, left: Math.max(8, Math.min(r.left + r.width / 2 - b.width / 2, window.innerWidth - b.width - 8)) })
  }, [open])

  useEffect(() => {
    if (!open) return
    const close = (e: Event) => {
      if (!btn.current?.contains(e.target as Node)) setOpen(false)
    }
    const key = (e: KeyboardEvent) => e.key === 'Escape' && setOpen(false)
    document.addEventListener('pointerdown', close)
    document.addEventListener('keydown', key)
    window.addEventListener('scroll', close, true)
    return () => {
      document.removeEventListener('pointerdown', close)
      document.removeEventListener('keydown', key)
      window.removeEventListener('scroll', close, true)
    }
  }, [open])

  if (!login) return null
  const text = !login.provider ? t('home.loginUnknown') : t(login.by === 'app' ? 'home.loginApp' : 'home.login', { name: login.provider })
  return (
    <>
      <button
        ref={btn}
        type="button"
        className="login-mark"
        aria-label={text}
        onPointerEnter={(e) => e.pointerType === 'mouse' && setOpen(true)}
        onPointerLeave={(e) => e.pointerType === 'mouse' && setOpen(false)}
        onFocus={(e) => e.currentTarget.matches(':focus-visible') && setOpen(true)}
        onBlur={() => setOpen(false)}
        onClick={() => setOpen(true)}
      >
        <Lock aria-hidden="true" />
      </button>
      {open && (
        <span ref={tip} className="tooltip login-mark__tip" aria-hidden="true" style={pos}>
          {text}
        </span>
      )}
    </>
  )
}

export function Skeleton({ w = '100%', h = 14, r }: { w?: number | string; h?: number; r?: number }) {
  return <span className="skeleton" aria-hidden="true" style={{ width: w, height: h, borderRadius: r }} />
}

export function SkeletonRows({ rows = 5, height = 56 }: { rows?: number; height?: number }) {
  return (
    <div className="list" aria-busy="true">
      {Array.from({ length: rows }, (_, i) => (
        <div key={i} className="mrow" style={{ minHeight: height }}>
          <div className="mrow__main">
            <Skeleton w={8} h={8} r={8} />
            <div className="stack" style={{ gap: 6, flex: 1 }}>
              <Skeleton w={`${40 + ((i * 17) % 30)}%`} />
              <Skeleton w="30%" h={10} />
            </div>
          </div>
          <Skeleton h={20} />
          <Skeleton h={12} />
          <Skeleton h={12} />
          <span />
        </div>
      ))}
    </div>
  )
}

export function EmptyState({
  icon,
  title,
  body,
  action,
  center,
}: {
  icon: ReactNode
  title: string
  body: ReactNode
  action?: ReactNode
  center?: boolean
}) {
  return (
    <div className={`state${center ? ' state--center' : ''}`}>
      <span className="state__icon">{icon}</span>
      <h3>{title}</h3>
      <p>{body}</p>
      {action}
    </div>
  )
}

export function ErrorState({ error, onRetry }: { error?: ApiError; onRetry?: () => void }) {
  const { t } = useI18n()
  if (error?.status === 403) return <Forbidden />
  return (
    <div className="state" role="alert">
      <span className="state__icon" data-tone="error">
        <AlertTriangle />
      </span>
      <h3>{error?.status === 0 ? t('error.network.title') : t('error.generic.title')}</h3>
      <p>{error?.status === 0 ? t('error.network.body') : t('error.generic.body')}</p>
      {error && (
        <details>
          <summary>{t('error.details')}</summary>
          <code className="mono">
            {error.status} · {error.code}
            {error.message && error.message !== error.code ? ` · ${error.message}` : ''}
          </code>
        </details>
      )}
      {onRetry && (
        <button className="btn" onClick={onRetry}>
          <RotateCw /> {t('action.retry')}
        </button>
      )}
    </div>
  )
}

export function Forbidden() {
  const { t } = useI18n()
  return (
    <div className="state">
      <span className="state__icon">
        <Lock />
      </span>
      <h3>{t('forbidden.title')}</h3>
      <p>{t('forbidden.body')}</p>
    </div>
  )
}

export function Field({
  label,
  hint,
  error,
  children,
  className,
}: {
  label: string
  hint?: ReactNode
  error?: string
  children: (id: string, describedBy?: string) => ReactNode
  className?: string
}) {
  const id = useId()
  const hintId = hint || error ? `${id}-hint` : undefined
  return (
    <div className={`field ${className ?? ''}`}>
      <label className="field__label" htmlFor={id}>
        {label}
      </label>
      {children(id, hintId)}
      {error ? (
        <span id={hintId} className="field__error" role="alert">
          {error}
        </span>
      ) : hint ? (
        <span id={hintId} className="field__hint">
          {hint}
        </span>
      ) : null}
    </div>
  )
}

/** An input that shows what is typed until it loses focus, so parsing each keystroke cannot rewrite it. */
export function DraftInput({ value, onText, ...rest }: Omit<InputHTMLAttributes<HTMLInputElement>, 'value' | 'onChange' | 'onBlur'> & { value: string | number; onText: (text: string) => void }) {
  const [text, setText] = useState<string | null>(null)
  return (
    <input
      {...rest}
      value={text ?? value}
      onChange={(e) => {
        setText(e.target.value)
        onText(e.target.value)
      }}
      onBlur={() => setText(null)}
    />
  )
}

export function Switch({
  checked,
  onChange,
  label,
  disabled,
}: {
  checked: boolean
  onChange: (v: boolean) => void
  label: string
  disabled?: boolean
}) {
  return (
    <label className="switch">
      <input type="checkbox" role="switch" checked={checked} disabled={disabled} onChange={(e) => onChange(e.target.checked)} aria-label={label} />
    </label>
  )
}

export function Segmented<V extends string>({
  value,
  options,
  onChange,
  label,
}: {
  value: V
  options: { value: V; label: string }[]
  onChange: (v: V) => void
  label: string
}) {
  return (
    <div className="segmented" role="radiogroup" aria-label={label}>
      {options.map((o) => (
        <button key={o.value} type="button" role="radio" aria-checked={o.value === value} onClick={() => onChange(o.value)}>
          {o.label}
        </button>
      ))}
    </div>
  )
}

export interface MenuItem {
  label: string
  icon?: ReactNode
  onSelect?: () => void
  href?: string
  danger?: boolean
  separator?: boolean
  /** Shown but inert (aria-disabled keeps it reachable with the arrow keys); `title` says why. */
  disabled?: boolean
  title?: string
}

/** Overflow menu rendered with position:fixed so lists with overflow never clip it. */
export function Menu({ trigger, items, label, triggerClass = 'icon-btn' }: { trigger: ReactNode; items: MenuItem[]; label: string; triggerClass?: string }) {
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState({ top: 0, left: 0 })
  const btn = useRef<HTMLButtonElement>(null)
  const menu = useRef<HTMLDivElement>(null)

  useLayoutEffect(() => {
    if (!open || !btn.current || !menu.current) return
    const r = btn.current.getBoundingClientRect()
    const m = menu.current.getBoundingClientRect()
    const top = r.bottom + 4 + m.height > window.innerHeight ? r.top - m.height - 4 : r.bottom + 4
    setPos({ top, left: Math.max(8, Math.min(r.right - m.width, window.innerWidth - m.width - 8)) })
    menu.current.querySelector<HTMLElement>('button,a')?.focus()
  }, [open])

  useEffect(() => {
    if (!open) return
    const close = (e: Event) => {
      if (menu.current?.contains(e.target as Node) || btn.current?.contains(e.target as Node)) return
      setOpen(false)
    }
    const key = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setOpen(false)
        btn.current?.focus()
      }
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault()
        const els = [...(menu.current?.querySelectorAll<HTMLElement>('button,a') ?? [])]
        const i = els.indexOf(document.activeElement as HTMLElement)
        els[(i + (e.key === 'ArrowDown' ? 1 : -1) + els.length) % els.length]?.focus()
      }
    }
    document.addEventListener('pointerdown', close)
    document.addEventListener('keydown', key)
    window.addEventListener('scroll', close, true)
    return () => {
      document.removeEventListener('pointerdown', close)
      document.removeEventListener('keydown', key)
      window.removeEventListener('scroll', close, true)
    }
  }, [open])

  return (
    <>
      <button ref={btn} className={triggerClass} aria-label={label} aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen((o) => !o)}>
        {trigger}
      </button>
      {open && (
        <div ref={menu} className="menu" role="menu" style={{ top: pos.top, left: pos.left }}>
          {items.map((it, i) =>
            it.separator ? (
              <hr key={i} />
            ) : it.href ? (
              <a key={i} role="menuitem" href={it.href} className={it.danger ? 'danger' : ''} onClick={() => setOpen(false)}>
                {it.icon}
                {it.label}
              </a>
            ) : (
              <button
                key={i}
                role="menuitem"
                className={it.danger ? 'danger' : ''}
                aria-disabled={it.disabled || undefined}
                title={it.title}
                onClick={() => {
                  if (it.disabled) return
                  setOpen(false)
                  it.onSelect?.()
                }}
              >
                {it.icon}
                {it.label}
              </button>
            ),
          )}
        </div>
      )}
    </>
  )
}

export function PageHeader({ title, sub, actions, back }: { title: string; sub?: ReactNode; actions?: ReactNode; back?: ReactNode }) {
  return (
    <header className="page__header">
      <div style={{ minWidth: 0 }}>
        {back}
        <h1 className="page__title">{title}</h1>
        {sub && <p className="page__sub">{sub}</p>}
      </div>
      {actions && <div className="page__actions">{actions}</div>}
    </header>
  )
}
