import { ChevronRight, Pause, Play, Send } from 'lucide-react'
import { useEffect, useMemo, useState } from 'react'
import { api } from '../api/client'
import { invalidate } from '../api/store'
import type { PilotActionState, PilotMode, PilotPolicy, PilotStatus } from '../api/types'
import { useFeedback } from '../components/feedback'
import { Field, Switch } from '../components/ui'
import { useI18n, type Key } from '../i18n'
import { errText } from '../lib/errText'
import { useSavePilot } from '../lib/savePilot'
import { useSession } from '../session'

/** The pilot's actions on the page: the plain rules, and the watchdog's, whose own page sets them all at
 * once. thresholds.tune goes to the self-improvement, so it doesn't show. */
const RULES = ['services.accept', 'services.classify', 'devices.name', 'updates.patch', 'monitors.archive']
const WATCHDOG = ['runbooks.on_alert', 'guests.start', 'updates.revert', 'monitors.fix', 'config.edit', 'command.run']

export const STATE_TONE: Record<PilotActionState, string | undefined> = {
  applying: 'pending',
  verifying: 'pending',
  done: undefined,
  failed: 'down',
  undone: 'paused',
  awaiting: 'maintenance',
  rejected: 'off',
  skipped: 'off',
}

export function PauseButton({ st }: { st: PilotStatus }) {
  const { t } = useI18n()
  const { save, busy } = useSavePilot()
  return (
    <button
      className={`btn ${st.paused ? 'btn--primary' : ''}`}
      onClick={() => save({ paused: !st.paused }, st.paused ? t('pilot.resumedToast') : t('pilot.pausedToast'))}
      disabled={busy}
      aria-busy={busy}
      aria-pressed={st.paused}
    >
      {st.paused ? <Play /> : <Pause />} {st.paused ? t('pilot.resumeShort') : t('pilot.pauseShort')}
    </button>
  )
}

export function PausedNote() {
  const { t } = useI18n()
  return (
    <div className="explain" data-status="paused" role="status">
      <Pause />
      <div>{t('pilot.pausedBody')}</div>
    </div>
  )
}

export function Rules({ st }: { st: PilotStatus }) {
  const { t } = useI18n()
  return (
    <>
      <RuleTable st={st} id="pilot-rules" ids={RULES} title={t('pilot.rules')} sub={t('pilot.rulesSub')} />
      <RuleTable st={st} id="pilot-watchdog" ids={WATCHDOG} title={t('pilot.watchdog')} sub={t('pilot.watchdogSub')} />
    </>
  )
}

function RuleTable({ st, id, ids, title: heading, sub }: { st: PilotStatus; id: string; ids: string[]; title: string; sub: string }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { save, busy } = useSavePilot()
  const modes: PilotMode[] = ['auto', 'ask', 'never']
  const rules = ids.map((x) => st.policies.find((p) => p.id === x)).filter((p): p is PilotPolicy => !!p)
  return (
    <section className="ax-section" aria-labelledby={id}>
      <div className="ax-section__head">
        <h2 className="ax-section__title" id={id}>
          {heading}
        </h2>
        <span className="faint">{sub}</span>
      </div>
      <div className="table-wrap">
        <table className="table ax-table ax-rules">
          <tbody>
            {rules.map((p) => {
              const title = t(`pilot.action.${p.id}` as Key)
              return (
                <tr key={p.id}>
                  <td>{title}</td>
                  <td data-align="end">
                    <div className="segmented" role="radiogroup" aria-label={t('pilot.modeLabel', { title })} title={p.locked ? (p.lockedReason ?? undefined) : undefined}>
                      {modes.map((m) => (
                        <button
                          key={m}
                          type="button"
                          role="radio"
                          aria-checked={p.mode === m}
                          disabled={!isAdmin || busy || (p.locked && m === 'auto')}
                          onClick={() => m !== p.mode && save({ policies: { [p.id]: m } })}
                        >
                          {t(`pilot.mode.${m}`)}
                        </button>
                      ))}
                    </div>
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}

/** The ntfy summary and the AI's suggestions to the rules, folded: set once, rarely looked at. */
export function PilotSettings({ st }: { st: PilotStatus }) {
  const { t, lang } = useI18n()
  const { isAdmin } = useSession()
  const { confirm, toast } = useFeedback()
  const { save, busy } = useSavePilot()
  const [sending, setSending] = useState(false)
  const [at, setAt] = useState(st.digest.at)
  useEffect(() => setAt(st.digest.at), [st.digest.at])
  const [max, setMax] = useState(String(st.maxPerHour))
  useEffect(() => setMax(String(st.maxPerHour)), [st.maxPerHour])
  const maxOk = Number.isInteger(Number(max)) && Number(max) >= 1 && Number(max) <= 100
  const days = useMemo(
    () => Array.from({ length: 7 }, (_, i) => ({ n: i + 1, label: new Date(2024, 0, 1 + i).toLocaleDateString(lang, { weekday: 'long' }) })),
    [lang],
  )
  const send = async () => {
    setSending(true)
    try {
      const r = await api.post<{ sent: boolean }>('/pilot/digest/send?period=day')
      invalidate('/pilot')
      toast({ text: r?.sent === false ? t('pilot.digest.notSent') : t('pilot.digest.sent') })
    } catch (e) {
      toast({ text: errText(e, t), tone: 'error' })
    } finally {
      setSending(false)
    }
  }
  const setExternal = async (v: boolean) => {
    if (v && !(await confirm({ title: t('pilot.ai.externalTitle'), body: t('pilot.ai.externalBody'), action: t('pilot.ai.externalAction'), danger: true }))) return
    save({ allowExternalAI: v })
  }
  const off = !isAdmin || busy
  return (
    <details className="panel fold">
      <summary className="panel__header">
        <h2 className="panel__title row" style={{ gap: 'var(--s-2)' }}>
          <ChevronRight size={16} className="fold__icon" aria-hidden="true" />
          {t('pilot.more')}
        </h2>
      </summary>
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{t('pilot.limit')}</strong>
          <span>{t('pilot.limitHint')}</span>
          <span>{t('pilot.limitUsed', { n: st.usedThisHour })}</span>
        </div>
        <Field label={t('pilot.limitMax')} error={maxOk ? undefined : t('pilot.limitRange')}>
          {(id, hint) => (
            <input
              id={id}
              aria-describedby={hint}
              aria-invalid={!maxOk}
              className="input num"
              type="number"
              min={1}
              max={100}
              value={max}
              disabled={off}
              onChange={(e) => setMax(e.target.value)}
              onBlur={() => maxOk && Number(max) !== st.maxPerHour && save({ maxPerHour: Number(max) })}
            />
          )}
        </Field>
      </div>
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{t('pilot.digest.daily')}</strong>
          <span>{t('pilot.digestIntro')}</span>
        </div>
        <Switch checked={st.digest.daily} disabled={off} onChange={(v) => save({ digest: { daily: v } })} label={t('pilot.digest.daily')} />
      </div>
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{t('pilot.digest.weekly')}</strong>
        </div>
        <Switch checked={st.digest.weekly} disabled={off} onChange={(v) => save({ digest: { weekly: v } })} label={t('pilot.digest.weekly')} />
      </div>
      <div className="setting-row pilot-digest__when">
        <Field label={t('pilot.digest.at')}>
          {(id) => (
            <input id={id} className="input num" type="time" value={at} disabled={off} onChange={(e) => setAt(e.target.value)} onBlur={() => at && at !== st.digest.at && save({ digest: { at } })} />
          )}
        </Field>
        <Field label={t('pilot.digest.weekday')}>
          {(id) => (
            <select id={id} className="select" value={st.digest.weekday} disabled={off || !st.digest.weekly} onChange={(e) => save({ digest: { weekday: Number(e.target.value) } })}>
              {days.map((x) => (
                <option key={x.n} value={x.n}>
                  {x.label}
                </option>
              ))}
            </select>
          )}
        </Field>
        <span className="spacer" />
        {isAdmin && (
          <button className="btn btn--sm" onClick={send} disabled={sending} aria-busy={sending}>
            <Send /> {t('pilot.digest.send')}
          </button>
        )}
      </div>
      <div className="setting-row">
        <div className="setting-row__text">
          <strong>{t('pilot.ai.use')}</strong>
          <span>{t('pilot.ai.useHint')}</span>
        </div>
        <Switch checked={st.useAI} disabled={off} onChange={(v) => save({ useAI: v })} label={t('pilot.ai.use')} />
      </div>
      {((st.ai.available && !st.ai.local) || st.allowExternalAI) && (
        <div className="setting-row">
          <div className="setting-row__text">
            <strong>{t('pilot.ai.external')}</strong>
            <span>{t('pilot.ai.externalHint')}</span>
          </div>
          <Switch checked={st.allowExternalAI} disabled={off} onChange={setExternal} label={t('pilot.ai.external')} />
        </div>
      )}
    </details>
  )
}
