import {
  AlertTriangle,
  Bot,
  Check,
  ChevronRight,
  CircleSlash,
  Clock,
  Database,
  History,
  Loader2,
  Maximize2,
  Play,
  Plus,
  SendHorizontal,
  ShieldAlert,
  Square,
  Trash2,
  Undo2,
  X,
} from 'lucide-react'
import { Fragment, useEffect, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from 'react'
import { api, ApiError } from '../api/client'
import { entry, setQueryData, useQuery } from '../api/store'
import type { AiServerStats, ChatConversation, ChatMessage, ChatStatus, ChatToolCall } from '../api/types'
import { useI18n, type Key } from '../i18n'
import { closeChat, setDrawerConversation, showChatList, takeRequest, useChat, useChatDrawer, useChatStatus, type Chat } from '../lib/chat'
import { BLOCK_ARGS, cardArgs, howItEnded, stoppable, whatToLookAt } from '../lib/chatCard'
import { drawerState } from '../lib/chatDrawer'
import { draftCreated, draftOf, draftRefused, withDraft, type Drafts } from '../lib/chatDrafts'
import { errText } from '../lib/errText'
import { Link, navigate } from '../lib/router'
import { listItem } from '../lib/rich'
import { useSession } from '../session'
import { CommandResult, CommandText, StopCommand } from './CommandCard'
import { useFeedback } from './feedback'
import { EmptyState, ErrorState, Skeleton } from './ui'

// ---------- model text: a small, safe markdown subset (never HTML, never links) ----------

function inline(text: string): ReactNode[] {
  return text.split(/(`[^`\n]+`|\*\*[^*\n]+\*\*)/g).map((part, i) => {
    if (part.startsWith('`') && part.endsWith('`') && part.length > 1) return <code key={i}>{part.slice(1, -1)}</code>
    if (part.startsWith('**') && part.endsWith('**') && part.length > 4) return <strong key={i}>{part.slice(2, -2)}</strong>
    return <Fragment key={i}>{part}</Fragment>
  })
}

export function ChatText({ text }: { text: string }) {
  const blocks: ReactNode[] = []
  const lines = text.split('\n')
  let para: string[] = []
  let list: { ordered: boolean; start: number; items: string[] } | null = null
  let code: string[] | null = null
  const flushPara = () => {
    if (para.length) blocks.push(<p key={blocks.length}>{inline(para.join(' '))}</p>)
    para = []
  }
  const flushList = () => {
    if (!list) return
    const items = list.items.map((it, i) => <li key={i}>{inline(it)}</li>)
    blocks.push(list.ordered ? <ol key={blocks.length} start={list.start}>{items}</ol> : <ul key={blocks.length}>{items}</ul>)
    list = null
  }
  for (const line of lines) {
    if (code) {
      if (line.trim().startsWith('```')) {
        blocks.push(<pre key={blocks.length}><code>{code.join('\n')}</code></pre>)
        code = null
      } else code.push(line)
      continue
    }
    if (line.trim().startsWith('```')) {
      flushPara()
      flushList()
      code = []
      continue
    }
    const li = listItem(line)
    if (li) {
      flushPara()
      if (list && list.ordered !== li.ordered) flushList()
      if (!list) list = { ordered: li.ordered, start: li.start, items: [] }
      list.items.push(li.text)
      continue
    }
    if (!line.trim()) {
      flushPara()
      flushList()
      continue
    }
    flushList()
    const h = line.match(/^#{1,6}\s+(.*)$/)
    if (h) {
      flushPara()
      blocks.push(<p key={blocks.length}><strong>{inline(h[1])}</strong></p>)
      continue
    }
    para.push(line.trim())
  }
  if (code) blocks.push(<pre key={blocks.length}><code>{(code as string[]).join('\n')}</code></pre>)
  flushPara()
  flushList()
  return <div className="chat-text">{blocks}</div>
}

// ---------- tool calls ----------

const MAIN_ARGS = ['container', 'unit', 'target', 'runbookId', 'name', 'mac', 'monitorId', 'machineId', 'incidentId', 'runId', 'approvalId', 'query', 'state', 'tag']

function mainArg(call: ChatToolCall) {
  for (const k of MAIN_ARGS) {
    const v = call.args?.[k]
    if (v != null && v !== '') return String(v)
  }
  return ''
}

function argText(v: unknown) {
  return typeof v === 'string' ? v : JSON.stringify(v)
}

function Args({ args }: { args: Record<string, unknown> }) {
  const entries = Object.entries(args ?? {}).filter(([k]) => k !== 'idempotencyKey')
  if (!entries.length) return null
  return (
    <dl className="chat-args">
      {entries.map(([k, v]) => {
        const text = argText(v)
        // Scripts keep their line breaks: flattened, a comment line hides the rest.
        const block = BLOCK_ARGS.includes(k) || /[\r\n]/.test(text)
        return (
          <Fragment key={k}>
            <dt>{k}</dt>
            <dd className={block ? 'mono chat-args__block' : 'mono'}>{text}</dd>
          </Fragment>
        )
      })}
    </dl>
  )
}

function ToolChip({ call }: { call: ChatToolCall }) {
  const { t } = useI18n()
  const arg = mainArg(call)
  const icon =
    call.state === 'running' ? <Loader2 className="spin" /> : call.state === 'failed' ? <AlertTriangle /> : <Check />
  return (
    <details className="chat-tool" data-state={call.state}>
      <summary>
        <span className="chat-tool__icon" aria-hidden="true">
          {icon}
        </span>
        <span className="truncate">
          {call.state === 'running' ? t('chat.tool.running', { title: call.title }) : call.title}
          {arg && <span className="mono faint"> · {arg}</span>}
        </span>
        {call.untrusted && (
          <span className="badge chat-tool__ext" title={t('chat.untrustedHint')}>
            <Database /> {t('chat.untrusted')}
          </span>
        )}
        <ChevronRight className="chat-tool__chev" aria-hidden="true" />
      </summary>
      <div className="chat-tool__body">
        {call.summary && <p>{call.summary}</p>}
        {call.sent && <p>{t('chat.sent')}</p>}
        <Args args={call.args} />
        <p className="faint mono" style={{ fontSize: 'var(--text-xs)' }}>
          {call.name}
        </p>
      </div>
    </details>
  )
}

const FINAL_ICON: Partial<Record<ChatToolCall['state'], ReactNode>> = {
  confirmed: <Check />,
  ran: <Check />,
  rejected: <CircleSlash />,
  expired: <Clock />,
  approval: <Clock />,
  stopped: <Square />,
  failed: <AlertTriangle />,
  interrupted: <AlertTriangle />,
}

const STATE_KEY: Partial<Record<ChatToolCall['state'], Key>> = {
  confirmed: 'chat.card.confirmed',
  ran: 'chat.card.confirmed',
  rejected: 'chat.card.rejected',
  expired: 'chat.card.expired',
  approval: 'chat.card.approval',
  stopped: 'chat.card.stopped',
  failed: 'chat.card.failed',
  running: 'chat.card.running',
  interrupted: 'chat.card.interrupted',
}

function CardArgs({ call }: { call: ChatToolCall }) {
  const { t } = useI18n()
  const args = cardArgs(call)
  if (!args.length) return null
  const say = (key: string | undefined, text: string) => (key && t(key as Key)) || text
  return (
    <dl className="chat-args">
      {args.map((a) => (
        <Fragment key={a.arg}>
          <dt>{say(`chat.arg.${a.arg}`, a.arg)}</dt>
          <dd className={a.block ? 'mono chat-args__block' : a.words || (a.key && t(a.key as Key)) ? undefined : 'mono'}>{a.list ? a.list.map((x) => say(x.key, x.text)).join(', ') : say(a.key, a.text)}</dd>
        </Fragment>
      ))}
    </dl>
  )
}

/** How a change ended, or that it is under way. */
function Outcome({ call }: { call: ChatToolCall }) {
  const { t } = useI18n()
  const end = call.action?.end
  const key = end && call.state === 'confirmed' ? 'chat.card.ran' : STATE_KEY[call.state]
  if (!key) return null
  const text = t(key)
  const said = end ? '' : call.action?.result || call.summary // the card says how the command ended
  const result = said === 'Done' || said === text ? '' : said // the plain result repeats the state
  const look = call.state === 'interrupted' ? whatToLookAt(call) : null
  return (
    <div className="chat-confirm__result" data-state={call.state}>
      {call.state === 'running' ? <Loader2 className="spin" /> : end && call.state === 'confirmed' && !howItEnded(end).ok ? <AlertTriangle /> : FINAL_ICON[call.state]}
      <span>
        {text}
        {look ? (
          <span className="chat-confirm__look">
            {t(look.key as Key)}. <Link to={look.to}>{t('chat.look.open')}</Link>
          </span>
        ) : (
          result && <span className="muted"> · {result}</span>
        )}
      </span>
    </div>
  )
}

function Diff({ call }: { call: ChatToolCall }) {
  const { t } = useI18n()
  const [, ...diff] = call.name === 'edit_app_config' ? (call.action?.description ?? '').split('\n') : []
  const why = call.action?.command?.handsOff?.length ? '' : call.action?.why // a command names every mark in its own block
  return (
    <>
      {why && <p className="chat-confirm__desc">{why[0].toUpperCase() + why.slice(1)}.</p>}
      {diff.length > 0 && (
        <div className="diff chat-confirm__diff" role="figure" aria-label={t('upd.diffLabel')} tabIndex={0}>
          {diff.map((l, i) => (
            <div key={i} className="diff__line mono" data-kind={l[0] === '-' ? 'del' : l[0] === '+' ? 'add' : l.trim() === '⋯' ? 'gap' : undefined}>
              <span aria-label={l[0] === '-' ? t('fix.removed') : l[0] === '+' ? t('fix.added') : undefined}>{l[0]}</span>
              <span>{l.slice(2)}</span>
            </div>
          ))}
        </div>
      )}
    </>
  )
}

/** A command, whole: what the assistant says of it apart from what Farranest has checked. */
function Command({ call }: { call: ChatToolCall }) {
  const { t } = useI18n()
  const c = call.action?.command
  if (!c) return null
  return (
    <CommandText card={c} label={t('chat.command.says')} why={String(call.args?.why ?? '')}>
      {call.state === 'pending' && <p className="chat-confirm__desc">{t('chat.command.once', { minutes: c.minutes })}</p>}
      {call.action?.end && <CommandResult end={call.action.end} />}
    </CommandText>
  )
}

/** How a change ended and, when the audit log can, how to undo it. */
function CardFoot({ call, chat }: { call: ChatToolCall; chat: Chat }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const undo = call.action?.undo
  const machine = stoppable(call)
  const run = async () => {
    setBusy(true)
    try {
      await chat.undo(undo!.auditId)
    } catch (err) {
      toast({ text: err instanceof ApiError && ['superseded', 'undo_failed'].includes(err.code) ? err.message : t('toast.undoFailed'), tone: 'error' })
      chat.reload()
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="chat-confirm__foot">
      <Outcome call={call} />
      {machine != null && <StopCommand machine={machine} />}
      {undo &&
        (undo.undoneAt ? (
          <span className="chat-confirm__undone" role="status">
            <Undo2 aria-hidden="true" /> {t('toast.undone')}
          </span>
        ) : (
          <button className="btn btn--sm" disabled={busy || chat.streaming} aria-label={t('chat.done.undo', { title: call.title })} onClick={() => void run()}>
            {busy ? <Loader2 className="spin" /> : <Undo2 />} {t('action.undo')}
          </button>
        ))}
    </div>
  )
}

function DoneCard({ call, chat }: { call: ChatToolCall; chat: Chat }) {
  const { t } = useI18n()
  return (
    <section className="chat-confirm chat-done" data-state={call.state} aria-label={t('chat.done.label', { title: call.title })}>
      <div className="chat-confirm__title">{call.title}</div>
      <CardArgs call={call} />
      <Diff call={call} />
      <Command call={call} />
      <CardFoot call={call} chat={chat} />
    </section>
  )
}

function ConfirmCard({ call, chat }: { call: ChatToolCall; chat: Chat }) {
  const { t } = useI18n()
  const action = call.action
  const pending = call.state === 'pending'
  const busy = action != null && chat.deciding === action.id
  return (
    <section
      className="chat-confirm"
      data-danger={call.destructive || undefined}
      data-state={call.state}
      aria-label={t('chat.card.label', { title: call.title })}
    >
      <div className="chat-confirm__head">
        <ShieldAlert aria-hidden="true" />
        <div style={{ minWidth: 0 }}>
          {pending && <div className="chat-confirm__kicker">{call.destructive ? t('chat.card.destructive') : t('chat.card.kicker')}</div>}
          <div className="chat-confirm__title">{call.title}</div>
        </div>
      </div>
      <CardArgs call={call} />
      <Diff call={call} />
      <Command call={call} />
      {call.final && pending && <p className="chat-confirm__desc">{t('chat.card.final')}</p>}
      {action?.tainted && pending && (
        <div className="chat-confirm__warn" role="note">
          <AlertTriangle aria-hidden="true" />
          <span>{t('chat.card.tainted')}</span>
        </div>
      )}
      {action?.unsure && pending && (
        <div className="chat-confirm__warn" role="note">
          <AlertTriangle aria-hidden="true" />
          <span>{t('chat.card.unsure')}</span>
        </div>
      )}
      {pending && action ? (
        <div className="chat-confirm__actions">
          <button className="btn btn--sm" disabled={chat.streaming || busy} onClick={() => void chat.decide(action.id, false)}>
            {t('action.cancel')}
          </button>
          <button
            className={`btn btn--sm ${call.destructive ? 'btn--danger' : 'btn--primary'}`}
            disabled={chat.streaming || busy}
            onClick={() => void chat.decide(action.id, true)}
          >
            {busy ? <Loader2 className="spin" /> : <Check />} {t(action.command ? 'chat.command.run' : 'chat.card.confirm')}
          </button>
        </div>
      ) : (
        <CardFoot call={call} chat={chat} />
      )}
    </section>
  )
}

function Message({ m, chat, live }: { m: ChatMessage; chat: Chat; live: boolean }) {
  const { t } = useI18n()
  if (m.role !== 'assistant')
    return (
      <div className="chat-msg chat-msg--user" data-queued={m.role === 'queued' || undefined}>
        <div className="chat-bubble">{m.text}</div>
        {m.role === 'queued' && <span className="chat-msg__queued faint">{t('chat.queued')}</span>}
      </div>
    )
  if (live && !m.text && !m.tools.length) return null // the status line says what it is doing
  const reads = m.tools.filter((c) => !c.effect)
  const effects = m.tools.filter((c) => c.effect)
  return (
    <div className="chat-msg chat-msg--ai">
      <span className="chat-avatar" aria-hidden="true">
        <Bot />
      </span>
      <div className="chat-msg__body">
        {reads.length > 0 && (
          <div className="chat-tools">
            {reads.map((c) => (
              <ToolChip key={c.id} call={c} />
            ))}
          </div>
        )}
        {m.text && <ChatText text={m.text} />}
        {live && m.text && <span className="chat-caret" aria-hidden="true" />}
        {effects.map((c) => (c.action?.id ? <ConfirmCard key={c.id} call={c} chat={chat} /> : <DoneCard key={c.id} call={c} chat={chat} />))}
        {m.error &&
          (m.stopped ? (
            <p className="chat-note">
              <Square aria-hidden="true" /> {m.error}
            </p>
          ) : (
            <div className="chat-error" role="note">
              <AlertTriangle /> {m.error}
            </div>
          ))}
      </div>
    </div>
  )
}

// ---------- intro and capabilities ----------

const CAN: [Key, string[]][] = [
  ['chat.can.logs', ['container_logs', 'unit_logs']],
  ['chat.can.restart', ['restart_container', 'start_container', 'stop_container', 'restart_unit']],
  ['chat.can.update', ['apply_update', 'revert_update', 'propose_update_fix', 'open_fix_pr']],
  ['chat.can.runbook', ['run_runbook']],
  ['chat.can.maintenance', ['open_maintenance']],
]

/** One line on what the AI server is doing, so a slow answer has a reason. */
export function AiServerLine({ fallback }: { fallback?: string }) {
  const { t, fmt } = useI18n()
  const q = useQuery<AiServerStats | null>('/chat/server', 5000)
  const s = q.data
  if (!s) return fallback ? <span className="faint truncate mono ai-line">{fallback}</span> : null
  const state = s.loading ? t('chat.server.loading') : s.busy > 0 ? t('chat.server.busy', { n: s.busy, slots: s.slots }) : t('chat.server.free')
  const speed = s.tokensPerSec > 0 ? t('chat.server.speed', { n: Math.round(s.tokensPerSec) }) : ''
  const detail = [
    s.model,
    s.tokensPerSec > 0 && t('chat.server.last', { tps: Math.round(s.tokensPerSec), read: fmt.num(s.prefillMs / 1000), cached: Math.round(s.cachedPct) }),
    s.vramTotal > 0 && t('chat.server.vram', { used: fmt.bytes(s.vramUsed), total: fmt.bytes(s.vramTotal), device: s.device }),
  ]
    .filter(Boolean)
    .join(' · ')
  return (
    <span className="faint truncate ai-line" title={detail}>
      {state}
      {speed && ` · ${speed}`}
    </span>
  )
}

function Capabilities({ status }: { status: ChatStatus }) {
  const { t } = useI18n()
  const names = new Set(status.tools.map((x) => x.name))
  const can = CAN.filter(([, tools]) => tools.some((n) => names.has(n))).map(([k]) => t(k))
  const effects = status.tools.some((x) => x.effect)
  return (
    <p className="chat-intro__can">
      {t('chat.can.read')}
      {can.length > 0 && `, ${can.join(', ')}`}. {effects ? t('chat.can.confirm') : t('chat.can.readOnly')}
    </p>
  )
}

function Disabled({ status }: { status: ChatStatus }) {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const key: Key =
    status.reason === 'airgap' ? 'chat.off.airgap' : status.reason === 'disabled' ? 'chat.off.disabled' : status.reason === 'no_binary' ? 'chat.off.noBinary' : 'chat.off.notConfigured'
  return (
    <EmptyState
      icon={<Bot />}
      title={t('chat.off.title')}
      body={`${t(key)} ${isAdmin ? '' : t('chat.off.askAdmin')}`}
      action={
        isAdmin && (
          <Link to="/settings/ai" className="btn btn--sm" onClick={() => closeChat()}>
            {t('chat.off.settings')}
          </Link>
        )
      }
    />
  )
}

const SUGGESTIONS: Key[] = ['chat.suggest.status', 'chat.suggest.updates', 'chat.suggest.machines', 'chat.suggest.review']

function Intro({ status, onPick }: { status: ChatStatus; onPick: (text: string) => void }) {
  const { t } = useI18n()
  return (
    <div className="chat-intro">
      <span className="chat-intro__mark" aria-hidden="true">
        <Bot />
      </span>
      <h2>{t('chat.intro.title')}</h2>
      <p className="muted">
        {status.source === 'auto' ? t('chat.intro.auto', { model: status.model, endpoint: status.endpoint }) : t('chat.intro.model', { model: status.model, endpoint: status.endpoint })}
      </p>
      <p className="chat-intro__server">
        <AiServerLine />
      </p>
      <Capabilities status={status} />
      <div className="chat-intro__suggest">
        {SUGGESTIONS.map((k) => (
          <button key={k} className="btn btn--sm" onClick={() => onPick(t(k))}>
            {t(k)}
          </button>
        ))}
      </div>
    </div>
  )
}

// ---------- the thread ----------

/** What the AI is doing at this moment, for how long it has worked, and how to stop it. */
function NowLine({ chat }: { chat: Chat }) {
  const { t } = useI18n()
  const [, tick] = useState(0)
  useEffect(() => {
    const id = window.setInterval(() => tick((n) => n + 1), 1000)
    return () => window.clearInterval(id)
  }, [])
  const m = [...chat.messages].reverse().find((x) => x.role === 'assistant')
  const call = m?.tools.find((c) => c.state === 'running')
  const arg = call && mainArg(call)
  const writing = chat.turn && m?.text && !m.tools.length && chat.messages[chat.messages.length - 1] === m
  const secs = chat.turn ? Math.max(0, Math.floor((Date.now() - chat.turn.since) / 1000)) : 0
  return (
    <div className="chat__now">
      <Loader2 className="spin" aria-hidden="true" />
      <span className="truncate" style={{ flex: 1 }}>
        {chat.turn?.stopping ? t('chat.stopping') : call ? t('chat.tool.running', { title: call.title }) : writing ? t('chat.writing') : t('chat.thinking')}
        {arg && <span className="mono faint"> · {arg}</span>}
      </span>
      <span className="mono faint" role="timer" aria-label={t('chat.elapsed')}>
        {Math.floor(secs / 60)}:{String(secs % 60).padStart(2, '0')}
      </span>
      <button type="button" className="btn btn--sm" disabled={!chat.turn || chat.turn.stopping} onClick={() => void chat.stop()}>
        <Square /> {t('chat.stop')}
      </button>
    </div>
  )
}

export function ChatThread({ chat, draft, setDraft }: { chat: Chat; draft: string; setDraft: (text: string) => void }) {
  const { t } = useI18n()
  const status = useChatStatus()
  const box = useRef<HTMLTextAreaElement>(null)
  const scroller = useRef<HTMLDivElement>(null)
  const stick = useRef(true)
  const enabled = !!status.data?.enabled

  const last = chat.messages[chat.messages.length - 1]
  const lastText = last ? last.text.length + last.tools.map((c) => c.state).join() : ''
  useEffect(() => {
    const el = scroller.current
    if (el && stick.current) el.scrollTop = el.scrollHeight
  }, [chat.messages.length, lastText, chat.error])

  useEffect(() => {
    // The answer may be another page's: never take the focus from what the person is on.
    if (!chat.streaming && document.activeElement === document.body) box.current?.focus({ preventScroll: true })
  }, [chat.streaming])

  useEffect(() => {
    const el = box.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, 180)}px`
  }, [draft])

  const submit = (e?: FormEvent) => {
    e?.preventDefault()
    if (!draft.trim() || !enabled) return
    setDraft('')
    stick.current = true
    void chat.send(draft)
  }
  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      submit()
    }
  }

  const pending = chat.messages.flatMap((m) => m.tools).filter((c) => c.state === 'pending').length
  const liveId = chat.turn ? [...chat.messages].reverse().find((m) => m.role === 'assistant')?.id : undefined
  const cut = !chat.streaming && !pending && last && last.id > 0 && (last.role === 'user' || !!last.error)

  let body: ReactNode
  if (status.error) body = <ErrorState error={status.error} onRetry={status.reload} />
  else if (!status.data || chat.loading)
    body = (
      <div className="stack" style={{ padding: 'var(--s-4)' }} aria-busy="true">
        <Skeleton w="60%" />
        <Skeleton w="80%" />
        <Skeleton w="40%" />
      </div>
    )
  else if (chat.loadError) body = <ErrorState error={chat.loadError} onRetry={chat.reload} />
  else if (!enabled && !chat.messages.length) body = <Disabled status={status.data} />
  else if (!chat.messages.length)
    body = (
      <Intro
        status={status.data}
        onPick={(text) => {
          stick.current = true
          void chat.send(text)
        }}
      />
    )
  else
    body = (
      <>
        {chat.messages.map((m) => (
          <Message key={m.id} m={m} chat={chat} live={m.id === liveId} />
        ))}
        {cut && enabled && (
          <button className="btn btn--sm chat__continue" onClick={() => void chat.resume()}>
            <Play /> {t('chat.continue')}
          </button>
        )}
      </>
    )

  return (
    <div className="chat">
      <div
        className="chat__scroll"
        ref={scroller}
        role="log"
        aria-label={t('chat.logLabel')}
        aria-busy={chat.streaming}
        onScroll={(e) => {
          const el = e.currentTarget
          stick.current = el.scrollHeight - el.scrollTop - el.clientHeight < 40
        }}
      >
        {body}
        {chat.error && (!chat.error.message || !chat.messages.some((m) => m.error === chat.error?.message)) && (
          <div className="chat-error" role="alert">
            <AlertTriangle />
            <span>{chat.error.network ? t('chat.errNetwork') : chat.error.message || t('chat.errGeneric')}</span>
          </div>
        )}
      </div>
      <div className="sr-only" aria-live="polite">
        {chat.streaming ? t('chat.thinking') : chat.finished.n ? chat.finished.text : ''}
      </div>
      <div className="sr-only" aria-live="assertive">
        {pending ? t('chat.pendingAnnounce', { n: pending }) : ''}
      </div>
      {chat.streaming && <NowLine chat={chat} />}
      <form className="chat__composer" onSubmit={submit}>
        <label htmlFor="chat-box-drawer" className="sr-only">
          {t('chat.placeholder')}
        </label>
        <textarea
          id="chat-box-drawer"
          ref={box}
          className="input chat__input"
          rows={1}
          maxLength={4000}
          placeholder={chat.turn ? t('chat.placeholderWorking') : pending ? t('chat.placeholderPending') : t('chat.placeholder')}
          value={draft}
          disabled={!enabled}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={onKey}
        />
        <button type="submit" className="icon-btn chat__send" disabled={!enabled || !draft.trim()} aria-label={t('chat.send')} title={t('chat.send')}>
          <SendHorizontal />
        </button>
      </form>
    </div>
  )
}

// ---------- the earlier conversations ----------

function ChatList({ openId, onPick, onDeleted }: { openId: number | null; onPick: (id: number) => void; onDeleted: (id: number) => void }) {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const q = useQuery<ChatConversation[]>('/chat/conversations')
  const box = useRef<HTMLElement>(null)

  const remove = async (c: ChatConversation, title: string) => {
    const body = t('chat.deleteBody', { title })
    if (!(await confirm({ title: t('chat.deleteTitle'), body: c.running ? `${body}. ${t('chat.deleteRunning')}` : body, action: t('chat.delete'), danger: true }))) return
    try {
      await api.del(`/chat/conversations/${c.id}`)
    } catch (err) {
      // 404: it was deleted already, from another page.
      if (!(err instanceof ApiError && err.status === 404)) return toast({ text: errText(err, t), tone: 'error' })
    }
    setQueryData<ChatConversation[]>('/chat/conversations', (entry('/chat/conversations').data as ChatConversation[]).filter((x) => x.id !== c.id))
    onDeleted(c.id)
    box.current?.focus() // its button is gone
  }

  let body: ReactNode
  if (q.error) body = <ErrorState error={q.error} onRetry={q.reload} />
  else if (!q.data)
    body = (
      <div className="stack" style={{ padding: 'var(--s-4)' }} aria-busy="true">
        <Skeleton w="60%" />
        <Skeleton w="80%" />
        <Skeleton w="40%" />
      </div>
    )
  else if (!q.data.length) body = <EmptyState icon={<History />} title={t('chat.noHistory')} body={t('chat.noHistoryBody')} />
  else
    body = (
      <ul>
        {q.data.map((c) => {
          const title = c.title || t('chat.untitled')
          return (
            <li key={c.id}>
              <button type="button" className="chat-list__item" aria-current={c.id === openId || undefined} onClick={() => onPick(c.id)}>
                <span className="truncate">{title}</span>
                <span className="faint">
                  <time dateTime={c.updatedAt}>{fmt.when(c.updatedAt)}</time>
                  {c.running && (
                    <>
                      <Loader2 className="spin" aria-hidden="true" /> {t('chat.writing')}
                    </>
                  )}
                  {c.pending > 0 && <span className="badge badge--accent">{t('chat.pendingN', { n: c.pending })}</span>}
                </span>
              </button>
              <button type="button" className="icon-btn" aria-label={t('chat.deleteOne', { title })} title={t('chat.delete')} onClick={() => void remove(c, title)}>
                <Trash2 />
              </button>
            </li>
          )
        })}
      </ul>
    )
  return (
    <section className="chat-list" id="chat-list" ref={box} tabIndex={-1} aria-label={t('chat.history')}>
      {body}
    </section>
  )
}

// ---------- the drawer ----------

export function ChatDrawer() {
  const { t } = useI18n()
  const d = useChatDrawer()
  const status = useChatStatus()
  const [drafts, setDrafts] = useState<Drafts>({})
  const chat = useChat(
    d.convId,
    d.open && !d.list,
    (id) => {
      setDrafts((x) => draftCreated(x, id))
      setDrawerConversation(id)
    },
    (id, text) => setDrafts((x) => draftRefused(x, id, text)),
  )
  const draft = draftOf(drafts, d.convId)
  const setDraft = (text: string, id = d.convId) => setDrafts((x) => withDraft(x, id, text))
  const panel = useRef<HTMLElement>(null)
  const history = useRef<HTMLButtonElement>(null)
  const opener = useRef<HTMLElement | null>(null)

  useEffect(() => {
    if (!d.open) return
    opener.current = document.activeElement as HTMLElement
    return () => opener.current?.focus?.()
  }, [d.open])

  useEffect(() => {
    if (!d.open) return
    const id = window.setTimeout(() => {
      if (!d.list && document.activeElement === history.current) return // the list was closed from its button
      panel.current?.querySelector<HTMLElement>(d.list ? '.chat-list' : 'textarea')?.focus()
    }, 30)
    return () => window.clearTimeout(id)
  }, [d.open, d.list])

  useEffect(() => {
    // Wait for the status: a question sent before it loads would land in the box instead.
    if (!d.open || !status.data) return
    const r = takeRequest()
    if (!r) return
    if (r.fresh) {
      chat.reset()
      setDrawerConversation(null)
    }
    if (r.send && status.data.enabled) void chat.send(r.text)
    else setDraft(r.text, r.fresh ? null : d.convId)
  }, [d.open, d.request, status.data]) // eslint-disable-line react-hooks/exhaustive-deps

  // The first time it opens on this page, it goes back to what was under way or has
  // just ended, on this device or on another.
  const looked = useRef(false)
  const began = useRef(false)
  began.current = chat.convId != null || chat.messages.length > 0 || draft !== ''
  useEffect(() => {
    if (!d.open || looked.current) return
    looked.current = true
    if (d.convId != null || d.request) return
    api
      .get<ChatConversation[]>('/chat/conversations')
      .then(([c]) => {
        const recent = c && Date.now() - Date.parse(c.updatedAt) < 3_600_000
        if (c && (c.running || c.pending > 0 || recent) && !began.current) setDrawerConversation(c.id)
      })
      .catch(() => {})
  }, [d.open]) // eslint-disable-line react-hooks/exhaustive-deps

  if (!d.open) return null
  return (
    <aside
      className="chat-drawer"
      ref={panel}
      role="dialog"
      aria-modal="false"
      aria-labelledby="chat-drawer-title"
      onKeyDown={(e) => {
        if (e.key === 'Escape') {
          e.stopPropagation()
          if (d.list) {
            history.current?.focus()
            showChatList(false)
          } else closeChat()
        }
      }}
    >
      <header className="chat-drawer__head">
        <Bot aria-hidden="true" />
        <div style={{ minWidth: 0, flex: 1 }}>
          <h2 id="chat-drawer-title">{t(d.list ? 'chat.history' : 'chat.title')}</h2>
          {status.data?.enabled && <AiServerLine fallback={status.data.model} />}
        </div>
        <button
          ref={history}
          className="icon-btn"
          onClick={() => showChatList(!d.list)}
          aria-expanded={d.list}
          aria-controls={d.list ? 'chat-list' : undefined}
          aria-label={t('chat.history')}
          title={t('chat.history')}
        >
          <History />
        </button>
        <button
          className="icon-btn"
          onClick={() => {
            // Already in a new one: start over. From another, what was left written in it waits there.
            if (d.convId == null && !d.list) setDraft('')
            chat.reset()
            setDrawerConversation(null)
            showChatList(false)
          }}
          aria-label={t('chat.new')}
          title={t('chat.new')}
        >
          <Plus />
        </button>
        <button
          className="icon-btn"
          onClick={() => {
            closeChat()
            navigate(chat.convId != null ? `/chat/${chat.convId}` : '/chat')
          }}
          aria-label={t('chat.fullPage')}
          title={t('chat.fullPage')}
        >
          <Maximize2 />
        </button>
        <button className="icon-btn" onClick={closeChat} aria-label={t('action.close')} title={t('action.close')}>
          <X />
        </button>
      </header>
      {d.list ? (
        <ChatList
          openId={d.convId}
          onPick={(id) => {
            setDrawerConversation(id)
            showChatList(false)
          }}
          onDeleted={(id) => {
            setDraft('', id)
            if (drawerState().convId !== id) return
            chat.reset()
            setDrawerConversation(null)
          }}
        />
      ) : (
        <ChatThread chat={chat} draft={draft} setDraft={setDraft} />
      )}
    </aside>
  )
}
