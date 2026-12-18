import { Compass } from 'lucide-react'
import { EmptyState } from '../components/ui'
import { useI18n } from '../i18n'
import { Link } from '../lib/router'

export function NotFound() {
  const { t } = useI18n()
  return (
    <div className="page">
      <EmptyState
        center
        icon={<Compass />}
        title={t('notFound.title')}
        body={t('notFound.body')}
        action={
          <Link to="/" className="btn">
            {t('notFound.home')}
          </Link>
        }
      />
    </div>
  )
}
