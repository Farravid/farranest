import { ArrowLeft } from 'lucide-react'
import { useI18n } from '../i18n'
import { canonical, SECTIONS } from '../lib/routes'
import { Link, usePath } from '../lib/router'

export function NotFound() {
  const { t } = useI18n()
  const path = usePath()
  // Suggest the section the broken path seems to belong to, when there is one.
  const top = '/' + (canonical(path).split('/')[1] ?? '')
  const near = SECTIONS.find((s) => s.to !== '/' && top === s.to)
  return (
    <div className="page">
      <section className="notfound" aria-labelledby="nf-title">
        <h1 id="nf-title">{t('notFound.title')}</h1>
        <p className="notfound__body">
          {t('nf.body')} <code>{path}</code>
        </p>
        <div className="row notfound__actions">
          {near && (
            <Link to={near.to} className="btn btn--primary">
              {t('nf.goSection', { section: t(near.key) })}
            </Link>
          )}
          <Link to="/" className={near ? 'btn' : 'btn btn--primary'}>
            {t('notFound.home')}
          </Link>
          {window.history.length > 1 && (
            <button type="button" className="btn btn--ghost" onClick={() => window.history.back()}>
              <ArrowLeft /> {t('nf.back')}
            </button>
          )}
        </div>
      </section>
    </div>
  )
}
