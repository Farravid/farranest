import { AlertTriangle, Download, FileCode } from 'lucide-react'
import { useQuery } from '../api/store'
import type { ConfigFileStatus } from '../api/types'
import { ErrorState, StatusDot } from '../components/ui'
import { useI18n } from '../i18n'
import { Link } from '../lib/router'
import { useSession } from '../session'
import { Block, FormSkeleton, Row, SectionHead } from './settingsKit'

// The YAML configuration file: its page in Settings and the marks on what it manages.

const DOCS = 'https://farravid.github.io/farranest/configuration-as-code/'

export function ManagedBadge() {
  const { t } = useI18n()
  return (
    <span className="badge" title={t('managed.badgeTitle')}>
      {t('managed.badge')}
    </span>
  )
}

export function ManagedNote({ configKey }: { configKey: string }) {
  const { t } = useI18n()
  return (
    <div className="explain">
      <FileCode />
      <div>
        <div>{t('managed.note', { key: configKey })}</div>
        <div className="muted" style={{ fontSize: 'var(--text-sm)' }}>
          {t('managed.noteBody')}
        </div>
      </div>
    </div>
  )
}

const problemTitle = (st: ConfigFileStatus) => (st.appliedAt ? 'cfgfile.problemTitle' : 'cfgfile.problemNew')

/** Over the monitor list while the file can't be used: what it asks for is not what runs. */
export function ConfigFileProblem() {
  const { t } = useI18n()
  const { isAdmin } = useSession()
  const { data } = useQuery<ConfigFileStatus>('/config-file')
  if (data?.state !== 'error') return null
  return (
    <div className="callout set-gap" data-tone="error" role="alert" style={{ marginBottom: 'var(--s-4)' }}>
      <AlertTriangle />
      <span>
        {t(problemTitle(data))} {isAdmin && <Link to="/settings/config-file">{t('cfgfile.problemLink')}</Link>}
      </span>
    </div>
  )
}

export function ConfigFileSection() {
  const { t, fmt } = useI18n()
  const q = useQuery<ConfigFileStatus>('/config-file', 30000)
  const st = q.data
  const head = <SectionHead title={t('settings.configFile')} intro={t('cfgfile.intro')} />
  if (q.error) return <ErrorState error={q.error} onRetry={q.reload} />
  if (!st)
    return (
      <>
        {head}
        <FormSkeleton />
      </>
    )
  const channels = st.managed.channels?.length ?? 0
  const manages = [
    t('cfgfile.monitors', { n: st.monitors }),
    st.managed.ntfy && 'ntfy',
    channels > 0 && t('cfgfile.channels', { n: channels }),
    st.managed.quietHours && t('notif.quiet'),
  ].filter(Boolean)
  const docs = (
    <a className="set-note" href={DOCS} target="_blank" rel="noopener">
      {t('cfgfile.docs')}
    </a>
  )
  return (
    <>
      {head}
      {st.state === 'error' && (
        <Block title={t(problemTitle(st))} hint={t('cfgfile.problemHint')}>
          <div className="table-wrap set-table" role="alert">
            <table className="table table--compact">
              <thead>
                <tr>
                  <th style={{ width: 72 }}>{t('cfgfile.col.line')}</th>
                  <th>{t('cfgfile.col.problem')}</th>
                </tr>
              </thead>
              <tbody>
                {st.problems.map((p, i) => (
                  <tr key={i}>
                    <td className="num">{p.line || '—'}</td>
                    <td style={{ whiteSpace: 'normal' }}>
                      {p.message}
                      {p.entry && <div className="faint mono">{p.entry}</div>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Block>
      )}
      {st.enabled ? (
        <Block foot={docs}>
          <Row label={t('cfgfile.file')} hint={st.appliedAt ? t('cfgfile.applied', { when: fmt.rel(st.appliedAt) }) : t('cfgfile.never')}>
            <code className="mono">{st.path}</code>
          </Row>
          <Row label={t('cfgfile.state')}>
            <span className="badge" data-status={st.state === 'ok' ? 'up' : 'down'}>
              <StatusDot status={st.state === 'ok' ? 'up' : 'down'} />
              {t(st.state === 'ok' ? 'cfgfile.ok' : 'cfgfile.error')}
            </span>
          </Row>
          <Row label={t('cfgfile.manages')}>
            <span>{manages.join(' · ')}</span>
          </Row>
        </Block>
      ) : (
        <Block title={t('cfgfile.off')} hint={t('cfgfile.offHint')} foot={docs}>
          <ol className="set-block__body stack cfgfile-steps">
            <li>{t('cfgfile.step1')}</li>
            <li>{t('cfgfile.step2')}</li>
            <li>{t('cfgfile.step3')}</li>
          </ol>
        </Block>
      )}
      <div className="panel">
        <Row label={t('cfgfile.export')} hint={t('cfgfile.exportHint')}>
          <a className="btn" href="api/v1/config-file/export" download>
            <Download /> {t('cfgfile.download')}
          </a>
        </Row>
      </div>
    </>
  )
}
