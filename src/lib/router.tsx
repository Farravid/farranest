import { useEffect, useState, type AnchorHTMLAttributes } from 'react'
import { canonical, scrollOnNav } from './routes'

export function current() {
  const h = window.location.hash.replace(/^#/, '')
  return h.startsWith('/') ? h : '/'
}

export function navigate(to: string, replace = false) {
  const target = canonical(to)
  if (replace) window.location.replace('#' + target)
  else window.location.hash = target
}

/** The current path; a legacy URL (bookmark, ntfy click) is replaced by its new route before anything renders. */
export function usePath() {
  const [path, setPath] = useState(() => {
    const c = current()
    const n = canonical(c)
    if (n !== c) window.location.replace('#' + n)
    return n
  })
  useEffect(() => {
    // Each history entry gets a key, so returning to it finds where the page was.
    const positions = new Map<string, number>()
    const mark = (): string => {
      const key: string = window.history.state?.key ?? Math.random().toString(36).slice(2)
      window.history.replaceState({ key }, '')
      return key
    }
    window.history.scrollRestoration = 'manual'
    let key = mark()
    let from = current()
    const on = () => {
      const c = current()
      const n = canonical(c)
      if (n !== c) {
        window.location.replace('#' + n)
        return
      }
      // The old page is still rendered here, so this is its position.
      positions.set(key, window.scrollY)
      key = mark()
      const y = scrollOnNav(from, c, positions.get(key))
      from = c
      setPath(c)
      // After React has drawn the page being scrolled.
      if (y !== null) requestAnimationFrame(() => window.scrollTo(0, y))
    }
    window.addEventListener('hashchange', on)
    return () => window.removeEventListener('hashchange', on)
  }, [])
  return path
}

/** Match "/monitors/:id/edit" against a path; returns params or null. */
export function match(pattern: string, path: string): Record<string, string> | null {
  const p = pattern.split('/').filter(Boolean)
  const a = path.split('?')[0].split('/').filter(Boolean)
  const params: Record<string, string> = {}
  for (let i = 0; i < Math.max(p.length, a.length); i++) {
    const seg = p[i]
    if (seg === undefined) return null
    if (seg.endsWith('?') && a[i] === undefined) continue
    if (a[i] === undefined) return null
    if (seg.startsWith(':')) params[seg.slice(1).replace('?', '')] = decodeURIComponent(a[i])
    else if (seg !== a[i]) return null
  }
  return params
}

export function Link({ to, ...rest }: { to: string } & AnchorHTMLAttributes<HTMLAnchorElement>) {
  return <a href={'#' + canonical(to)} {...rest} />
}
