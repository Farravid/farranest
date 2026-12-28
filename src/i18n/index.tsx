import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { ChunkError, importChunk } from '../lib/chunk'
import type { es } from './es'

export type Lang = 'es' | 'en'
export type Key = keyof typeof es
type Dict = Record<Key, string>
// Only the language in use is downloaded.
const dicts: Record<Lang, () => Promise<Dict>> = {
  es: () => import('./es').then((m) => m.es),
  en: () => import('./en').then((m) => m.en),
}
// Here and not in the dictionaries, which are what failed to load.
const broken: Record<Lang, [string, string]> = {
  es: ['No se han podido cargar los textos de Farranest.', 'Recargar'],
  en: ['Farranest’s texts couldn’t be loaded.', 'Reload'],
}

function initialLang(): Lang {
  const v = localStorage.getItem('farranest.lang') ?? navigator.language.slice(0, 2)
  const l: Lang = v === 'es' ? 'es' : 'en'
  setLangCookie(l)
  return l
}

// The server reads this cookie to translate the messages it generates.
function setLangCookie(l: Lang) {
  document.cookie = `farranest_lang=${l}; path=/; max-age=31536000; SameSite=Strict`
}

export type T = (key: Key, vars?: Record<string, string | number>) => string

function makeFmt(lang: Lang) {
  const locale = lang === 'es' ? 'es-ES' : 'en-GB'
  const nf1 = new Intl.NumberFormat(locale, { maximumFractionDigits: 1 })
  const nf2 = new Intl.NumberFormat(locale, { minimumFractionDigits: 2, maximumFractionDigits: 2 })
  const nf0 = new Intl.NumberFormat(locale, { maximumFractionDigits: 0 })
  const nf1f = new Intl.NumberFormat(locale, { minimumFractionDigits: 1, maximumFractionDigits: 1 })
  const dtf = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short', year: 'numeric', hour: '2-digit', minute: '2-digit' })
  const dtNoYear = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' })
  const tf = new Intl.DateTimeFormat(locale, { hour: '2-digit', minute: '2-digit' })
  const tfs = new Intl.DateTimeFormat(locale, { hour: '2-digit', minute: '2-digit', second: '2-digit' })
  const df = new Intl.DateTimeFormat(locale, { day: 'numeric', month: 'short' })
  const wd = new Intl.DateTimeFormat(locale, { weekday: 'short' })
  const dur = (ms: number) => {
    const s = Math.max(0, Math.round(ms / 1000))
    if (s < 60) return `${s} s`
    const m = Math.floor(s / 60)
    if (m < 60) return `${m} min`
    const h = Math.floor(m / 60)
    if (h < 24) return m % 60 ? `${h} h ${m % 60} min` : `${h} h`
    const d = Math.floor(h / 24)
    return h % 24 ? `${d} d ${h % 24} h` : `${d} d`
  }
  return {
    rel(iso: string | number | null | undefined) {
      if (!iso) return '—'
      const diff = (new Date(iso).getTime() - Date.now()) / 1000
      const a = Math.abs(diff)
      if (a < 45) return lang === 'es' ? 'ahora' : 'now'
      // Same units as dur ("7 h", "3 d") so relative and absolute spans read alike.
      const span =
        a < 3600 ? `${Math.round(a / 60)} min` : a < 86400 ? `${Math.round(a / 3600)} h` : `${Math.round(a / 86400)} d`
      if (lang === 'es') return diff < 0 ? `hace ${span}` : `dentro de ${span}`
      return diff < 0 ? `${span} ago` : `in ${span}`
    },
    since: (iso: string | number | null | undefined) => (iso ? dur(Date.now() - new Date(iso).getTime()) : '—'),
    dur,
    // A full 100 reads as «100 %»: «100,00 %» down a column of uptimes is noise.
    pct: (v: number | null | undefined, digits = 2, fixed = false) =>
      v == null ? '—' : v === 100 ? '100 %' : `${digits === 2 ? nf2.format(v) : (fixed ? nf1f : nf1).format(v)} %`,
    ms: (v: number | null | undefined) => (v == null ? '—' : `${nf0.format(v)} ms`),
    num: (v: number) => nf1.format(v),
    num2: (v: number) => nf2.format(v),
    int: (v: number) => nf0.format(v),
    dateTime: (iso: string | number) => dtf.format(new Date(iso)),
    time: (iso: string | number, seconds = false) => (seconds ? tfs : tf).format(new Date(iso)),
    /** Time alone for today, day and time within the year, with the year otherwise. */
    when(iso: string | number) {
      const d = new Date(iso)
      const now = new Date()
      if (d.toDateString() === now.toDateString()) return tf.format(d)
      return (d.getFullYear() === now.getFullYear() ? dtNoYear : dtf).format(d)
    },
    day: (iso: string | number) => df.format(new Date(iso)),
    weekday: (iso: string | number) => wd.format(new Date(iso)),
    // fixed: always one decimal above bytes, so a column of values lines up.
    bytes(n: number | null | undefined, fixed = false) {
      if (n == null) return '—'
      const u = ['B', 'KB', 'MB', 'GB', 'TB']
      let i = 0
      let v = n
      while (v >= 1024 && i < u.length - 1) {
        v /= 1024
        i++
      }
      return `${i === 0 ? nf0.format(v) : fixed ? nf1f.format(v) : v >= 100 ? nf0.format(v) : nf1.format(v)} ${u[i]}`
    },
    rate(bps: number | null | undefined) {
      if (bps == null) return '—'
      const u = ['B/s', 'KB/s', 'MB/s', 'GB/s']
      let i = 0
      let v = bps
      while (v >= 1024 && i < u.length - 1) {
        v /= 1024
        i++
      }
      return `${v >= 100 || i === 0 ? nf0.format(v) : nf1.format(v)} ${u[i]}`
    },
  }
}
export type Fmt = ReturnType<typeof makeFmt>

interface Ctx {
  lang: Lang
  setLang: (l: Lang) => void
  t: T
  fmt: Fmt
  /** The language last asked for didn't load, so the page stays in the one it was in. */
  failure?: ChunkError
}
const I18nCtx = createContext<Ctx | null>(null)

export function I18nProvider({ children }: { children: ReactNode }) {
  const [loaded, setLoaded] = useState<{ lang: Lang; dict: Dict }>()
  const [failure, setFailure] = useState<ChunkError>()
  const wanted = useRef<Lang>(undefined)
  const started = useRef(false)
  const show = useCallback((lang: Lang) => {
    wanted.current = lang
    return importChunk(`lang.${lang}`, dicts[lang], started.current).then(
      (dict) => {
        if (wanted.current !== lang) return
        started.current = true
        setLoaded({ lang, dict })
      },
      (err) => {
        if (wanted.current === lang) throw err
      },
    )
  }, [])
  useEffect(() => {
    const lang = initialLang()
    // theme-init.js guesses Spanish for any language but English; initialLang() picks English.
    document.documentElement.lang = lang
    show(lang)
      .catch(() => new Promise((r) => setTimeout(r, 1000)).then(() => show(lang)))
      .catch(setFailure)
  }, [show])
  const setLang = useCallback((l: Lang) => {
    localStorage.setItem('farranest.lang', l)
    setLangCookie(l)
    document.documentElement.lang = l
    show(l).catch(setFailure)
  }, [show])
  const value = useMemo<Ctx | null>(() => {
    if (!loaded) return null
    const { lang, dict: d } = loaded
    const plural = new Intl.PluralRules(lang === 'es' ? 'es-ES' : 'en-GB')
    // A count in vars.n picks the `<key>_one` form when the language has one.
    const t: T = (key, vars) => {
      const form = typeof vars?.n === 'number' ? d[`${key}_${plural.select(vars.n)}` as Key] : undefined
      let s = form ?? d[key]
      // Keys built at run time (`bk.source.${x}`) can miss; show nothing rather than the raw key.
      if (s == null) {
        if (import.meta.env.DEV) console.warn('missing i18n key', key)
        return ''
      }
      if (vars) for (const [k, v] of Object.entries(vars)) s = s.replaceAll(`{${k}}`, String(v))
      return s
    }
    return { lang, setLang, t, fmt: makeFmt(lang), failure }
  }, [loaded, setLang, failure])
  if (!value && failure) {
    const [text, reload] = broken[wanted.current ?? 'en']
    return (
      <div className="auth">
        <div className="auth__card">
          <div className="state" role="alert">
            <h3>{text}</h3>
            <button className="btn" onClick={() => location.reload()}>
              {reload}
            </button>
          </div>
        </div>
      </div>
    )
  }
  if (!value) return null
  return <I18nCtx.Provider value={value}>{children}</I18nCtx.Provider>
}

export function useI18n() {
  const c = useContext(I18nCtx)
  if (!c) throw new Error('I18nProvider missing')
  return c
}
