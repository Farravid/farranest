// A command that waits for a person: in the chat, or proposed by an agent with nobody there.
import { AlertTriangle, Check, Loader2, Square, X } from 'lucide-react'
import { useCallback, useEffect, useState, type ReactNode } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate } from '../api/store'
import type { ChatCommand, CommandEnd, PilotCommand } from '../api/types'
import { useI18n, type Key } from '../i18n'
import { endTitle, howItEnded, keepsRefusing, longOutput } from '../lib/chatCard'
import type { CardProof } from '../lib/reviewApproval'
import { useFeedback } from './feedback'

/** The whole command: what the agent says of it, apart from what Farranest has checked. */
export function CommandText({ card, label, why, children }: { card: ChatCommand; label: string; why: string; children?: ReactNode }) {
  const { t } = useI18n()
  return (
    <>
      <div className="chat-command__says">
        <div className="chat-command__label">{label}</div>
        <p>{why}</p>
      </div>
      <div className="chat-command__checked">
        <div className="chat-command__label">{t('chat.command.checked')}</div>
        <pre className="chat-command__text mono" aria-label={t('chat.command.text')}>
          {card.shown}
        </pre>
        <dl className="chat-args">
          <dt>{t('chat.command.machine')}</dt>
          <dd>{card.machine}</dd>
          <dt>{t('machine.f.hostname')}</dt>
          <dd className="mono">{card.hostname || '—'}</dd>
          <dt>{t('machine.fingerprint')}</dt>
          <dd className="mono">{card.fingerprint}</dd>
          <dt>{t('chat.command.user')}</dt>
          <dd>{t('chat.command.admin', { user: card.user })}</dd>
          <dt>SHA-256</dt>
          <dd className="mono">{card.sha256}</dd>
        </dl>
        {card.odd && (
          <div className="chat-confirm__warn" role="note">
            <AlertTriangle aria-hidden="true" />
            <span>{t('chat.command.odd')}</span>
          </div>
        )}
        {card.handsOff?.length > 0 && (
          <div className="chat-confirm__warn" role="note">
            <AlertTriangle aria-hidden="true" />
            <span>{t('chat.command.handsOff', { names: card.handsOff.join(', ') })}</span>
          </div>
        )}
        {children}
      </div>
    </>
  )
}

/** How a command ended and what it printed. */
export function CommandResult({ end }: { end: CommandEnd }) {
  const { t } = useI18n()
  const how = howItEnded(end)
  const text = end.output?.trimEnd()
  const out = text && (
    <pre className="chat-command__text chat-command__out mono" tabIndex={0} aria-label={t('cmd.out')}>
      {text}
    </pre>
  )
  return (
    <div className="chat-command__end">
      <p className="chat-command__how" data-ok={how.ok}>
        {how.ok ? <Check aria-hidden="true" /> : <AlertTriangle aria-hidden="true" />} {t(how.key as Key, how.vars)}
      </p>
      {!text ? (
        <p className="muted">{t(end.output == null ? 'cmd.out.gone' : 'cmd.out.none')}</p>
      ) : longOutput(text) ? (
        <details>
          <summary>{t('cmd.out.long', { n: text.split('\n').length })}</summary>
          {out}
        </details>
      ) : (
        <>
          <div className="chat-command__label">{t('cmd.out')}</div>
          {out}
        </>
      )}
      {end.dropped > 0 && <p className="muted">{t('cmd.out.dropped', { n: end.dropped })}</p>}
      {end.cut && <p className="muted">{t('cmd.out.cut')}</p>}
    </div>
  )
}

/** Follows a command that was approved here, whoever approved it, until the person closes how it ended. */
export function FollowedCommand({ id, title, onClose }: { id: number; title: string; onClose: (id: number) => void }) {
  const { t } = useI18n()
  const [p, setP] = useState<PilotCommand | null>(null)
  const over = p && p.state !== 'applying'
  useEffect(() => {
    if (over) return
    const look = async () => {
      const now = await api.post<PilotCommand>(`/pilot/actions/${id}/command`).catch(() => null)
      if (now?.state === 'awaiting') onClose(id)
      else if (now) setP(now)
    }
    void look()
    const timer = window.setInterval(() => void look(), 2000)
    return () => window.clearInterval(timer)
  }, [id, over, onClose])
  if (!over && !p?.end) return null
  return (
    <li className="well" role="status">
      <p className="ov-dec__meta">{t(endTitle(p?.end))}</p>
      <strong className="ov-strong">{title}</strong>
      <div className="ov-command">
        <pre className="chat-command__text mono" aria-label={t('chat.command.text')}>
          {p!.command}
        </pre>
        {p!.end && <CommandResult end={p!.end} />}
        {over ? !p.end?.state.match(/stopped|timeout/) && p.result && <p className="ov-dec__sum">{p.result}</p> : <p className="ov-dec__sum">{t('pcmd.ran')}</p>}
      </div>
      <div className="ov-dec__act">
        <button className="btn btn--sm btn--ghost" onClick={() => onClose(id)}>
          <X /> {t('pcmd.end.dismiss')}
        </button>
      </div>
    </li>
  )
}

/** Stops the command that runs on that machine; how it ended comes with the card. */
export function StopCommand({ machine }: { machine: number }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const stop = async () => {
    setBusy(true)
    try {
      await api.post(`/machines/${machine}/command/stop`)
    } catch (err) {
      toast({ text: err instanceof ApiError ? err.message : t('chat.command.notStopped'), tone: 'error' })
      setBusy(false)
    }
  }
  return (
    <button className="btn btn--sm btn--danger" disabled={busy} aria-label={t('chat.command.stopIt')} onClick={() => void stop()}>
      {busy ? <Loader2 className="spin" /> : <Square />} {t('chat.command.stop')}
    </button>
  )
}

/** A proposed command, for an administrator: opening it looks at the problem again, and without its card there is nothing to approve. */
export function ProposedCommand({ id, deciding, busy, decide }: { id: number; deciding?: string; busy: boolean; decide: (verb: 'approve' | 'reject', card?: CardProof) => void }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [p, setP] = useState<PilotCommand | null>(null)
  const [failed, setFailed] = useState(false)
  const load = useCallback(async () => {
    setFailed(false)
    try {
      const now = await api.post<PilotCommand>(`/pilot/actions/${id}/command`)
      setP(now)
      if (now.state === 'awaiting' || now.state === 'applying') return
      if (now.result) toast({ text: now.result })
      invalidate('/review')
    } catch {
      setFailed(true)
    }
  }, [id, toast])
  useEffect(() => {
    void load()
  }, [load])

  if (deciding !== undefined)
    return (
      <div className="ov-dec__act">
        <p className="ov-dec__busy" role="status">
          <Loader2 className="spin" size={14} aria-hidden="true" /> {t('review.deciding', { who: deciding })}
        </p>
        {p && <StopCommand machine={p.machineId} />}
      </div>
    )
  return (
    <div className="ov-command">
      {p?.card && (
        <CommandText card={p.card} label={t('pcmd.says')} why={p.why}>
          <p className="chat-confirm__desc">{t('pcmd.once', { minutes: p.card.minutes })}</p>
        </CommandText>
      )}
      {!p && !failed && (
        <p className="ov-dec__busy" role="status">
          <Loader2 className="spin" size={14} aria-hidden="true" /> {t('pcmd.checking')}
        </p>
      )}
      {(failed || p?.refused) && (
        <p className="ov-dec__busy" role="alert">
          {p?.refused || t('pcmd.failed')}
        </p>
      )}
      {p?.refused && (
        <>
          <div className="chat-command__says">
            <div className="chat-command__label">{t('pcmd.says')}</div>
            <p>{p.why}</p>
          </div>
          <pre className="chat-command__text mono" aria-label={t('chat.command.text')}>
            {p.command}
          </pre>
        </>
      )}
      <div className="ov-dec__act">
        {p?.card ? (
          <button className="btn btn--sm btn--danger" disabled={busy} onClick={() => decide('approve', p.card ?? undefined)}>
            {busy ? <Loader2 className="spin" /> : <Check />} {t('chat.command.run')}
          </button>
        ) : (
          (failed || (p?.refused && !keepsRefusing(p.refusedCode))) && (
            <button className="btn btn--sm" disabled={busy} onClick={() => void load()}>
              {t('action.retry')}
            </button>
          )
        )}
        <button className="btn btn--sm btn--ghost" disabled={busy} onClick={() => decide('reject')}>
          <X /> {t('machines.reject')}
        </button>
      </div>
    </div>
  )
}
