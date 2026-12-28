/**
 * The hub's events while the tab is visible. `open` says whether some may have been `missed`: the connection was
 * lost, the tab was hidden, or the caller says so of the time before. `lost`: the connection failed; each retry that
 * fails says it again, and hiding the tab doesn't.
 *
 * A hidden tab lets go of its connection because without HTTPS a browser opens six to a host, all its tabs
 * together: with one held by each tab, the sixth can't load anything.
 */
export function liveSource(url: string, types: string[], onEvent: (type: string, data: unknown) => void, missed = false) {
  let es: EventSource | undefined
  let retry = 1000
  let timer: ReturnType<typeof setTimeout> | undefined
  const close = () => {
    clearTimeout(timer)
    es?.close()
  }
  const open = () => {
    es = new EventSource(url, { withCredentials: true })
    es.onopen = () => {
      retry = 1000
      onEvent('open', { missed })
      missed = false
    }
    for (const t of types) {
      es.addEventListener(t, (e) => {
        let data: unknown = null
        try {
          data = JSON.parse((e as MessageEvent).data)
        } catch {
          // an event without data still says that something changed
        }
        onEvent(t, data)
      })
    }
    es.onerror = () => {
      close()
      missed = true
      onEvent('lost', null)
      timer = setTimeout(open, retry)
      retry = Math.min(retry * 2, 30000)
    }
  }
  const follow = () => {
    close()
    if (document.hidden) missed = true
    else open()
  }
  document.addEventListener('visibilitychange', follow)
  follow()
  return () => {
    document.removeEventListener('visibilitychange', follow)
    close()
  }
}
