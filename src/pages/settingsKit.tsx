import type { InputHTMLAttributes, ReactNode } from 'react'
import { Skeleton } from '../components/ui'
import { useI18n } from '../i18n'

// Building blocks shared by the Settings sections (Settings.tsx, SettingsUpdatePolicy.tsx, AiConnections.tsx).

/** The section's title (the nav item's name), one line of purpose and its actions. */
export function SectionHead({ title, intro, actions }: { title: string; intro?: ReactNode; actions?: ReactNode }) {
  return (
    <header className="set-head">
      <div className="set-head__text">
        <h2>{title}</h2>
        {intro && <p>{intro}</p>}
      </div>
      {actions && <div className="set-head__actions">{actions}</div>}
    </header>
  )
}

/** A titled group of settings. `control` sits at the right of the title (usually the group's on/off switch). */
export function Block({ title, hint, control, children, foot, className }: { title?: ReactNode; hint?: ReactNode; control?: ReactNode; children?: ReactNode; foot?: ReactNode; className?: string }) {
  return (
    <section className={`panel set-block ${className ?? ''}`}>
      {title && (
        <div className="set-block__head">
          <div className="set-block__title">
            <h3>{title}</h3>
            {hint && <p>{hint}</p>}
          </div>
          {control}
        </div>
      )}
      {children}
      {foot && <div className="set-block__foot">{foot}</div>}
    </section>
  )
}

/** One setting: name and a line of explanation on the left, the control on the right. */
export function Row({ label, hint, children, htmlFor }: { label: ReactNode; hint?: ReactNode; children: ReactNode; htmlFor?: string }) {
  return (
    <div className="setting-row">
      <div className="setting-row__text">
        {htmlFor ? (
          <label htmlFor={htmlFor} className="setting-row__label">
            {label}
          </label>
        ) : (
          <strong>{label}</strong>
        )}
        {hint && <span>{hint}</span>}
      </div>
      {children}
    </div>
  )
}

/** A number input with its unit drawn inside the field («300 s»). */
export function UnitInput({ unit, className, ...rest }: InputHTMLAttributes<HTMLInputElement> & { unit: string }) {
  return (
    <span className={`input-unit ${className ?? ''}`}>
      <input type="number" className="input num" {...rest} />
      <span aria-hidden="true">{unit}</span>
    </span>
  )
}

/** The single save of a form, at its foot; it stays in view while the form is longer than the screen. */
export function SaveFoot({ dirty, busy, disabled, label, note }: { dirty: boolean; busy: boolean; disabled?: boolean; label?: string; note?: ReactNode }) {
  const { t } = useI18n()
  return (
    <div className="set-save" data-dirty={dirty || undefined}>
      <span className="set-save__state" role="status">
        {note ?? (dirty ? t('settings.unsaved') : t('settings.allSaved'))}
      </span>
      <button className="btn btn--primary" disabled={busy || !dirty || disabled} aria-busy={busy}>
        {label ?? t('action.save')}
      </button>
    </div>
  )
}

export function FormSkeleton({ rows = 2 }: { rows?: number }) {
  return (
    <div className="panel">
      <div className="panel__body stack">
        {Array.from({ length: rows }, (_, i) => (
          <div className="stack" key={i} style={{ gap: 'var(--s-2)' }}>
            <Skeleton w="30%" />
            <Skeleton h={32} />
          </div>
        ))}
      </div>
    </div>
  )
}

/** Same JSON, same settings: enough to know whether a draft differs from what the server holds. */
export const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b)
