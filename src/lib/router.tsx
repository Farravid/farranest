import { useEffect, useState, type AnchorHTMLAttributes } from 'react'

function current() {
  const h = window.location.hash.replace(/^#/, '')
  return h.startsWith('/') ? h : '/'
}

export function navigate(to: string, replace = false) {
  if (replace) window.location.replace('#' + to)
  else window.location.hash = to
}

export function usePath() {
  const [path, setPath] = useState(current)
  useEffect(() => {
    const on = () => {
      setPath(current())
      window.scrollTo(0, 0)
    }
    window.addEventListener('hashchange', on)
    return () => window.removeEventListener('hashchange', on)
  }, [])
  return path
}

/** Match "/uptime/:id/edit" against a path; returns params or null. */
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
  return <a href={'#' + to} {...rest} />
}
