import { ArrowLeft, MessageSquare, MoreHorizontal, Pencil, Plus, Trash2 } from 'lucide-react'
import { useEffect, useState, type FormEvent } from 'react'
import { api, ApiError } from '../api/client'
import { invalidate, useQuery } from '../api/store'
import type { ChatConversation } from '../api/types'
import { ChatThread } from '../components/Chat'
import { useFeedback } from '../components/feedback'
import { EmptyState, ErrorState, Menu, PageHeader, SkeletonRows } from '../components/ui'
import { useI18n } from '../i18n'
import { closeChat, useChat } from '../lib/chat'
import { Link, navigate } from '../lib/router'

export function ChatPage({ id }: { id: number | null }) {
  const { t, fmt } = useI18n()
  const { confirm, toast } = useFeedback()
  const list = useQuery<ChatConversation[]>('/chat/conversations')
  const chat = useChat(id, (nid) => navigate(`/chat/${nid}`, true))
  const [draft, setDraft] = useState('')
  const [renaming, setRenaming] = useState<number | null>(null)
  const [title, setTitle] = useState('')
  const current = list.data?.find((c) => c.id === chat.convId)

  // The drawer and this page would show the same conversation twice.
  useEffect(() => closeChat(), [])

  const fail = (e: unknown) => toast({ text: e instanceof ApiError && e.message !== e.code ? e.message : t('error.generic.title'), tone: 'error' })

  const remove = async (c: ChatConversation) => {
    const ok = await confirm({ title: t('chat.deleteTitle'), body: t('chat.deleteBody', { title: c.title || t('chat.untitled') }), action: t('chat.delete'), danger: true })
    if (!ok) return
    try {
      await api.del(`/chat/conversations/${c.id}`)
      invalidate('/chat/conversations')
      if (c.id === chat.convId) navigate('/chat', true)
    } catch (e) {
      fail(e)
    }
  }
  const removeAll = async () => {
    const ok = await confirm({ title: t('chat.deleteAllTitle'), body: t('chat.deleteAllBody'), action: t('chat.deleteAll'), danger: true })
    if (!ok) return
    try {
      await api.del('/chat/conversations')
      invalidate('/chat/conversations')
      navigate('/chat', true)
      chat.reset()
    } catch (e) {
      fail(e)
    }
  }
  const rename = async (e: FormEvent, c: ChatConversation) => {
    e.preventDefault()
    setRenaming(null)
    if (!title.trim() || title.trim() === c.title) return
    try {
      await api.patch(`/chat/conversations/${c.id}`, { title: title.trim() })
      invalidate('/chat/conversations')
    } catch (err) {
      fail(err)
    }
  }
  const fresh = () => {
    chat.reset()
    setDraft('')
    navigate('/chat')
  }

  return (
    <div className="page chat-page" data-open={id != null || undefined}>
      <PageHeader
        title={t('chat.title')}
        sub={t('chat.pageSub')}
        actions={
          <>
            {(list.data?.length ?? 0) > 0 && (
              <button className="btn btn--ghost" onClick={removeAll}>
                <Trash2 /> {t('chat.deleteAll')}
              </button>
            )}
            <button className="btn btn--primary" onClick={fresh}>
              <Plus /> {t('chat.new')}
            </button>
          </>
        }
      />
      <div className="chat-layout">
        <nav className="panel chat-list" aria-label={t('chat.history')}>
          <div className="panel__header">
            <h2 className="panel__title">{t('chat.history')}</h2>
          </div>
          {list.loading && <SkeletonRows rows={4} height={44} />}
          {list.error && <ErrorState error={list.error} onRetry={list.reload} />}
          {list.data && list.data.length === 0 && <EmptyState icon={<MessageSquare />} title={t('chat.noHistory')} body={t('chat.noHistoryBody')} />}
          <ul>
            {list.data?.map((c) => (
              <li key={c.id} aria-current={c.id === chat.convId ? 'page' : undefined}>
                {renaming === c.id ? (
                  <form onSubmit={(e) => rename(e, c)} className="chat-list__rename">
                    <label className="sr-only" htmlFor={`rn-${c.id}`}>
                      {t('chat.rename')}
                    </label>
                    <input
                      id={`rn-${c.id}`}
                      className="input"
                      autoFocus
                      maxLength={120}
                      value={title}
                      onChange={(e) => setTitle(e.target.value)}
                      onBlur={(e) => rename(e as unknown as FormEvent, c)}
                      onKeyDown={(e) => e.key === 'Escape' && setRenaming(null)}
                    />
                  </form>
                ) : (
                  <>
                    <Link to={`/chat/${c.id}`} className="chat-list__item">
                      <span className="truncate">{c.title || t('chat.untitled')}</span>
                      <span className="faint">
                        {fmt.rel(c.updatedAt)}
                        {c.pending > 0 && <span className="badge badge--accent chat-list__pending">{t('chat.pendingN', { n: c.pending })}</span>}
                      </span>
                    </Link>
                    <Menu
                      label={t('chat.menu', { title: c.title || t('chat.untitled') })}
                      trigger={<MoreHorizontal />}
                      items={[
                        {
                          label: t('chat.rename'),
                          icon: <Pencil />,
                          onSelect: () => {
                            setTitle(c.title)
                            setRenaming(c.id)
                          },
                        },
                        { label: t('chat.delete'), icon: <Trash2 />, onSelect: () => void remove(c), danger: true },
                      ]}
                    />
                  </>
                )}
              </li>
            ))}
          </ul>
        </nav>
        <section className="panel chat-main" aria-label={current?.title || t('chat.new')}>
          {id != null && (
            <Link to="/chat" className="back-link chat-main__back">
              <ArrowLeft /> {t('chat.history')}
            </Link>
          )}
          <ChatThread chat={chat} draft={draft} setDraft={setDraft} />
        </section>
      </div>
    </div>
  )
}
