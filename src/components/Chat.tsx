import {
  AlertTriangle,
  Bot,
  Check,
  ChevronRight,
  CircleSlash,
  Clock,
  Database,
  Loader2,
  Maximize2,
  Plus,
  SendHorizontal,
  ShieldAlert,
  Square,
  Undo2,
  X,
} from 'lucide-react'
import { Fragment, useEffect, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from 'react'
import { ApiError } from '../api/client'
import { useQuery } from '../api/store'
import type { AiServerStats, ChatMessage, ChatStatus, ChatToolCall } from '../api/types'
import { useI18n, type Key } from '../i18n'
import { closeChat, setDrawerConversation, useChat, useChatDrawer, type Chat } from '../lib/chat'
import { Link, navigate } from '../lib/router'
import { useSession } from '../session'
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
  let list: { ordered: boolean; items: string[] } | null = null
  let code: string[] | null = null
  const flushPara = () => {
    if (para.length) blocks.push(<p key={blocks.length}>{inline(para.join(' '))}</p>)
    para = []
  }
  const flushList = () => {
    if (!list) return
    const items = list.items.map((it, i) => <li key={i}>{inline(it)}</li>)
    blocks.push(list.ordered ? <ol key={blocks.length}>{items}</ol> : <ul key={blocks.length}>{items}</ul>)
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
    const li = line.match(/^\s*([-*•]|\d+[.)])\s+(.*)$/)
    if (li) {
      flushPara()
      const ordered = /\d/.test(li[1])
      if (list && list.ordered !== ordered) flushList()
      if (!list) list = { ordered, items: [] }
      list.items.push(li[2])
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

const BLOCK_ARGS = ['script', 'plan', 'criteria', 'thresholds']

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
  failed: <AlertTriangle />,
}

const STATE_KEY: Partial<Record<ChatToolCall['state'], Key>> = {
  confirmed: 'chat.card.confirmed',
  ran: 'chat.card.confirmed',
  rejected: 'chat.card.rejected',
  expired: 'chat.card.expired',
  approval: 'chat.card.approval',
  failed: 'chat.card.failed',
  running: 'chat.card.running',
}

/** How a change ended, or that it is under way. */
function Outcome({ call }: { call: ChatToolCall }) {
  const { t } = useI18n()
  const key = STATE_KEY[call.state]
  if (!key) return null
  const text = t(key)
  const said = call.action?.result || call.summary
  const result = said === 'Done' ? '' : said // the hub's plain result, in English, repeats the state
  return (
    <div className="chat-confirm__result" data-state={call.state}>
      {call.state === 'running' ? <Loader2 className="spin" /> : FINAL_ICON[call.state]}
      <span>
        {text}
        {result && <span className="muted"> · {result}</span>}
      </span>
    </div>
  )
}

/** What an action does. A change of a file brings its differences, a line each. */
function Description({ call }: { call: ChatToolCall }) {
  const { t } = useI18n()
  const text = call.action?.description || call.title
  const [head, ...diff] = call.name === 'edit_app_config' ? text.split('\n') : [text]
  return (
    <>
      <p className="chat-confirm__desc">{head}</p>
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

/** A change done without asking: what it was, how it went and, if there is one, its undo. */
function DoneCard({ call, chat }: { call: ChatToolCall; chat: Chat }) {
  const { t } = useI18n()
  const { toast } = useFeedback()
  const [busy, setBusy] = useState(false)
  const undo = call.action?.undo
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
    <section className="chat-confirm chat-done" data-state={call.state} aria-label={t('chat.done.label', { title: call.title })}>
      <Description call={call} />
      <div className="chat-done__foot">
        <Outcome call={call} />
        {undo &&
          (undo.undoneAt ? (
            <span className="chat-done__undone" role="status">
              <Undo2 aria-hidden="true" /> {t('toast.undone')}
            </span>
          ) : (
            <button className="btn btn--sm" disabled={busy || chat.streaming} aria-label={t('chat.done.undo', { title: call.title })} onClick={() => void run()}>
              {busy ? <Loader2 className="spin" /> : <Undo2 />} {t('action.undo')}
            </button>
          ))}
      </div>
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
          <div className="chat-confirm__kicker">{call.destructive ? t('chat.card.destructive') : t('chat.card.kicker')}</div>
          <div className="chat-confirm__title">{call.title}</div>
        </div>
      </div>
      {action?.description && <Description call={call} />}
      {call.name !== 'edit_app_config' && <Args args={call.args} />}
      {action?.tainted && pending && (
        <div className="chat-confirm__warn" role="note">
          <AlertTriangle aria-hidden="true" />
          <span>{t('chat.card.tainted')}</span>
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
            {busy ? <Loader2 className="spin" /> : <Check />} {t('chat.card.confirm')}
          </button>
        </div>
      ) : (
        <Outcome call={call} />
      )}
    </section>
  )
}

function Message({ m, chat, live }: { m: ChatMessage; chat: Chat; live: boolean }) {
  const { t } = useI18n()
  if (m.role === 'user')
    return (
      <div className="chat-msg chat-msg--user">
        <div className="chat-bubble">{m.text}</div>
      </div>
    )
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
        {m.text ? <ChatText text={m.text} /> : live && !m.tools.length ? <span className="chat-typing">{t('chat.thinking')}</span> : null}
        {live && m.text && <span className="chat-caret" aria-hidden="true" />}
        {effects.map((c) => (c.action?.id ? <ConfirmCard key={c.id} call={c} chat={chat} /> : <DoneCard key={c.id} call={c} chat={chat} />))}
        {m.error && (
          <div className="chat-error" role="note">
            <AlertTriangle /> {m.error}
          </div>
        )}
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

export function useChatStatus() {
  return useQuery<ChatStatus>('/chat/status')
}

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

const SUGGESTIONS: Key[] = ['chat.suggest.status', 'chat.suggest.updates', 'chat.suggest.machines']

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

export function ChatThread({ chat, compact, draft, setDraft }: { chat: Chat; compact?: boolean; draft: string; setDraft: (s: string) => void }) {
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
    if (!chat.streaming) box.current?.focus({ preventScroll: true })
  }, [chat.streaming])

  useEffect(() => {
    const el = box.current
    if (!el) return
    el.style.height = 'auto'
    el.style.height = `${Math.min(el.scrollHeight, 180)}px`
  }, [draft])

  const submit = async (e?: FormEvent) => {
    e?.preventDefault()
    if (!draft.trim() || chat.streaming || !enabled) return
    const text = draft
    setDraft('')
    stick.current = true
    const ok = await chat.send(text)
    if (!ok) setDraft(text)
  }
  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault()
      void submit()
    }
  }

  const pending = chat.messages.flatMap((m) => m.tools).filter((c) => c.state === 'pending').length
  const liveId = chat.streaming ? [...chat.messages].reverse().find((m) => m.role === 'assistant')?.id : undefined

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
        {chat.streaming && !liveId && (
          <div className="chat-msg chat-msg--ai">
            <span className="chat-avatar" aria-hidden="true">
              <Bot />
            </span>
            <span className="chat-typing">{t('chat.thinking')}</span>
          </div>
        )}
      </>
    )

  return (
    <div className="chat" data-compact={compact || undefined}>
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
        {chat.error && (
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
      <form className="chat__composer" onSubmit={submit}>
        <label htmlFor={compact ? 'chat-box-drawer' : 'chat-box'} className="sr-only">
          {t('chat.placeholder')}
        </label>
        <textarea
          id={compact ? 'chat-box-drawer' : 'chat-box'}
          ref={box}
          className="input chat__input"
          rows={1}
          maxLength={4000}
          placeholder={pending ? t('chat.placeholderPending') : t('chat.placeholder')}
          value={draft}
          disabled={!enabled}
          onChange={(e) => setDraft(e.target.value)}
          onKeyDown={onKey}
          aria-describedby={compact ? undefined : 'chat-hint'}
        />
        {chat.streaming ? (
          <button type="button" className="icon-btn chat__send" onClick={chat.stop} aria-label={t('chat.stop')} title={t('chat.stop')}>
            <Square />
          </button>
        ) : (
          <button type="submit" className="icon-btn chat__send" disabled={!enabled || !draft.trim()} aria-label={t('chat.send')} title={t('chat.send')}>
            <SendHorizontal />
          </button>
        )}
      </form>
      {!compact && (
        <p className="chat__hint faint" id="chat-hint">
          {t('chat.hint')}
        </p>
      )}
    </div>
  )
}

// ---------- the drawer ----------

export function ChatDrawer() {
  const { t } = useI18n()
  const d = useChatDrawer()
  const status = useChatStatus()
  const chat = useChat(d.convId, (id) => setDrawerConversation(id))
  const [draft, setDraft] = useState('')
  const panel = useRef<HTMLElement>(null)
  const opener = useRef<HTMLElement | null>(null)
  const handled = useRef(0)

  useEffect(() => {
    if (!d.open) return
    opener.current = document.activeElement as HTMLElement
    const id = window.setTimeout(() => panel.current?.querySelector<HTMLTextAreaElement>('textarea')?.focus(), 30)
    return () => {
      window.clearTimeout(id)
      opener.current?.focus?.()
    }
  }, [d.open])

  useEffect(() => {
    const r = d.request
    // Wait for the status: a question sent before it loads would land in the box instead.
    if (!d.open || !r || r.nonce === handled.current || !status.data) return
    handled.current = r.nonce
    if (r.fresh) {
      chat.reset()
      setDrawerConversation(null)
    }
    if (r.send && status.data?.enabled) void chat.send(r.text)
    else setDraft(r.text)
  }, [d.open, d.request, status.data]) // eslint-disable-line react-hooks/exhaustive-deps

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
          closeChat()
        }
      }}
    >
      <header className="chat-drawer__head">
        <Bot aria-hidden="true" />
        <div style={{ minWidth: 0, flex: 1 }}>
          <h2 id="chat-drawer-title">{t('chat.title')}</h2>
          {status.data?.enabled && <AiServerLine fallback={status.data.model} />}
        </div>
        <button
          className="icon-btn"
          onClick={() => {
            chat.reset()
            setDrawerConversation(null)
            setDraft('')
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
      <ChatThread chat={chat} compact draft={draft} setDraft={setDraft} />
    </aside>
  )
}
