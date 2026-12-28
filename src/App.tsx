import { useCallback, useEffect, useMemo, useState } from 'react'
import { api, connect, isPreview, onSignedOut, setCsrf } from './api/client'
import { clearCache, startLiveUpdates } from './api/store'
import { SCOPES, type Bootstrap, type Scope, type User } from './api/types'
import { Lazy, lazyNamed } from './components/Lazy'
import { Shell } from './components/Shell'
import { ErrorState, Skeleton, SkeletonRows } from './components/ui'
import { useI18n } from './i18n'
import { FarranestMark } from './lib/icons'
import { match, navigate, usePath } from './lib/router'
import { closeChat, openChat, setDrawerConversation } from './lib/chat'
import { Home } from './pages/Home'
import { SessionCtx, type Session } from './session'

// Home's code is in the first download; every other page brings its own when it opens.
const Login = lazyNamed(() => import('./pages/Auth'), 'Login')
const Setup = lazyNamed(() => import('./pages/Auth'), 'Setup')
const AgentDetailPage = lazyNamed(() => import('./pages/Agents'), 'AgentDetailPage')
const AgentsPage = lazyNamed(() => import('./pages/Agents'), 'AgentsPage')
const Maintenance = lazyNamed(() => import('./pages/Maintenance'), 'Maintenance')
const NotFound = lazyNamed(() => import('./pages/Misc'), 'NotFound')
const UpdateDetailPage = lazyNamed(() => import('./pages/Updates'), 'UpdateDetailPage')
const UpdateRunPage = lazyNamed(() => import('./pages/Updates'), 'UpdateRunPage')
const Updates = lazyNamed(() => import('./pages/Updates'), 'Updates')
const JobDetailPage = lazyNamed(() => import('./pages/Backups'), 'JobDetailPage')
const TaskEditorPage = lazyNamed(() => import('./pages/Tasks'), 'TaskEditorPage')
const TasksPage = lazyNamed(() => import('./pages/Tasks'), 'TasksPage')
const RepoNewPage = lazyNamed(() => import('./pages/Repos'), 'RepoNewPage')
const RepoPage = lazyNamed(() => import('./pages/Repos'), 'RepoPage')
const MachinePackagesPage = lazyNamed(() => import('./pages/SystemUpdates'), 'MachinePackagesPage')
const DeviceDetail = lazyNamed(() => import('./pages/Network'), 'DeviceDetail')
const NetworkPage = lazyNamed(() => import('./pages/Network'), 'NetworkPage')
const MonitorEditor = lazyNamed(() => import('./pages/MonitorEditor'), 'MonitorEditor')
const Settings = lazyNamed(() => import('./pages/Settings'), 'Settings')
const Incidents = lazyNamed(() => import('./pages/Uptime'), 'Incidents')
const MonitorDetail = lazyNamed(() => import('./pages/Uptime'), 'MonitorDetail')
const MonitorList = lazyNamed(() => import('./pages/MonitorList'), 'MonitorList')
const ContainerDetail = lazyNamed(() => import('./pages/Machines'), 'ContainerDetail')
const MachineDetail = lazyNamed(() => import('./pages/Machines'), 'MachineDetail')
const Machines = lazyNamed(() => import('./pages/Machines'), 'Machines')
const RunDetail = lazyNamed(() => import('./pages/Runbooks'), 'RunDetail')
const ActivityPage = lazyNamed(() => import('./pages/Activity'), 'ActivityPage')
const HouseReviewPage = lazyNamed(() => import('./pages/HouseReview'), 'HouseReviewPage')
const MapPage = lazyNamed(() => import('./pages/Map'), 'MapPage')

// Older servers send only a role; derive the scopes the same way the server's presets do.
function scopesOf(u: User): Scope[] {
  if (u.scopes) return u.scopes
  return u.role === 'admin' ? [...SCOPES] : ['read']
}

function Splash() {
  return (
    <div className="auth" aria-busy="true">
      <div className="auth__card stack" style={{ alignItems: 'center' }}>
        <span style={{ width: 40, height: 40, display: 'block' }}>
          <FarranestMark />
        </span>
        <Skeleton w={160} h={10} />
      </div>
    </div>
  )
}

/** Chat is a side panel, not a page: /chat and /chat/:id open it over Overview. */
function OpenChat({ id }: { id: number | null }) {
  useEffect(() => {
    if (id != null) setDrawerConversation(id)
    openChat()
    navigate('/', true)
  }, [id])
  return null
}

function Routes({ path }: { path: string }) {
  const [p, qs] = path.split('?')
  const query = useMemo(() => new URLSearchParams(qs ?? ''), [qs])
  let m: Record<string, string> | null
  if (p === '/') return <Home query={query} />

  if (p === '/monitors') return <MonitorList key={qs} query={query} />
  if (p === '/monitors/new') return <MonitorEditor query={query} />
  if (p === '/monitors/maintenance') return <Maintenance query={query} />
  if (p === '/monitors/incidents') return <Incidents />
  if ((m = match('/monitors/:id/edit', p))) return <MonitorEditor key={m.id} id={Number(m.id)} query={query} />
  if ((m = match('/monitors/:id', p))) return <MonitorDetail key={m.id} id={Number(m.id)} />

  if (p === '/infrastructure/machines') return <Machines />
  if ((m = match('/infrastructure/machines/:id', p))) return <MachineDetail key={m.id} id={Number(m.id)} query={query} />
  if (p === '/infrastructure/network') return <NetworkPage key={qs} query={query} />
  if ((m = match('/infrastructure/network/:mac', p))) return <DeviceDetail key={m.mac} id={m.mac} />
  if (p === '/infrastructure/map') return <MapPage query={query} />

  if (p === '/containers') return <Updates key={qs} query={query} />
  if (p === '/containers/system') return <Updates key="system" query={SYSTEM_VIEW} />
  if ((m = match('/containers/system/:id', p))) return <MachinePackagesPage key={m.id} id={Number(m.id)} />
  if ((m = match('/containers/runs/:id', p))) return <UpdateRunPage key={m.id} id={Number(m.id)} />
  if ((m = match('/containers/:id/update', p))) return <UpdateDetailPage key={m.id} id={m.id} />
  if ((m = match('/containers/:id', p))) return <ContainerDetail key={m.id} id={m.id} />

  if (p === '/automation/tasks') return <TasksPage key={qs} filter={query.get('f')} />
  if (p === '/automation/tasks/new') return <TaskEditorPage key="new" />
  if ((m = match('/automation/tasks/:id/edit', p))) return <TaskEditorPage key={m.id} id={Number(m.id)} />
  if ((m = match('/automation/tasks/:id', p))) return <JobDetailPage key={m.id} id={Number(m.id)} />
  if (p === '/automation/backups') return <TasksPage key="backup" filter="backup" />
  if (p === '/automation/backups/new') return <TaskEditorPage key="plan" plan />
  if (p === '/automation/backups/repos/new') return <RepoNewPage />
  if ((m = match('/automation/backups/repos/:id', p))) return <RepoPage key={m.id} id={Number(m.id)} />
  if ((m = match('/automation/backups/:id', p)) && /^\d+$/.test(m.id)) return <JobDetailPage key={m.id} id={Number(m.id)} />
  if (p === '/automation/pilot') return <AgentsPage />
  if ((m = match('/automation/pilot/:id', p))) return <AgentDetailPage key={m.id} id={m.id} />
  if (p === '/automation/review') return <HouseReviewPage />
  if (p === '/automation/activity') return <ActivityPage />
  if ((m = match('/automation/activity/runs/:id', p))) return <RunDetail key={m.id} id={Number(m.id)} />

  if ((m = match('/settings/:section?', p))) return <Settings section={m.section} />
  if (p === '/chat') return <OpenChat id={null} />
  if ((m = match('/chat/:id', p))) return <OpenChat id={Number(m.id)} />
  return <NotFound />
}

const SYSTEM_VIEW = new URLSearchParams('v=system')

export function App() {
  const { lang, setLang } = useI18n()
  const path = usePath()
  const [boot, setBoot] = useState<Bootstrap | null>(null)
  const [failed, setFailed] = useState(false)

  const load = useCallback(async () => {
    setFailed(false)
    try {
      const b = await connect()
      setCsrf(b.csrf)
      setBoot(b)
    } catch {
      setFailed(true)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  const authed = !!boot?.authenticated && !!boot.user
  useEffect(() => {
    if (authed) return startLiveUpdates(lang)
  }, [authed, lang])

  const onLogin = useCallback(
    (user: User) => {
      if (user.language === 'es' || user.language === 'en') setLang(user.language)
      setBoot((b) => b && { ...b, authenticated: true, setupRequired: false, user })
      clearCache()
    },
    [setLang],
  )

  const signOut = useCallback(() => {
    setCsrf('')
    clearCache()
    closeChat()
    setBoot((b) => b && { ...b, authenticated: false, user: undefined })
  }, [])
  useEffect(() => {
    if (authed) return onSignedOut(signOut)
  }, [authed, signOut])

  const session = useMemo<Session | null>(() => {
    if (!boot?.user) return null
    return {
      boot,
      user: boot.user,
      isAdmin: scopesOf(boot.user).includes('admin'),
      can: (scope) => scopesOf(boot.user!).includes(scope),
      logout: async () => {
        await api.post('/auth/logout').catch(() => {})
        signOut()
        navigate('/', true)
      },
      refresh: async () => {
        const b = await api.get<Bootstrap>('/bootstrap')
        setBoot(b)
      },
    }
  }, [boot, signOut])

  if (failed)
    return (
      <div className="auth">
        <div className="auth__card">
          <ErrorState onRetry={load} />
        </div>
      </div>
    )
  if (!boot) return <Splash />

  const resumeSetup = authed && boot.setupCompleted === false && !isPreview()
  if (boot.setupRequired || resumeSetup || (path === '/setup' && (authed || isPreview())))
    return (
      <Lazy wait={<Splash />}>
        <Setup
          startAt={boot.setupRequired || isPreview() ? 'admin' : 'docker'}
          // Ask the server again: "boot" is from before the account existed and
          // still says the wizard is not completed. Not through load(), which
          // would replace the wizard with an error page if it fails.
          onFinish={async () => {
            const b = await api.get<Bootstrap>('/bootstrap')
            setCsrf(b.csrf)
            setBoot(b)
            navigate('/', true)
          }}
        />
      </Lazy>
    )
  if (!authed || !session)
    return (
      <Lazy wait={<Splash />}>
        <Login boot={boot} onLogin={onLogin} />
      </Lazy>
    )

  return (
    <SessionCtx.Provider value={session}>
      <Shell path={path}>
        <Lazy at={path} wait={<SkeletonRows />}>
          <Routes path={path} />
        </Lazy>
      </Shell>
    </SessionCtx.Provider>
  )
}
