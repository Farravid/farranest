import { useCallback, useEffect, useMemo, useState } from 'react'
import { api, connect, isPreview, setCsrf } from './api/client'
import { clearCache, startLiveUpdates } from './api/store'
import { SCOPES, type Bootstrap, type Scope, type User } from './api/types'
import { Shell } from './components/Shell'
import { ErrorState, Skeleton } from './components/ui'
import { useI18n } from './i18n'
import { FarranestMark } from './lib/icons'
import { match, navigate, usePath } from './lib/router'
import { Login, Setup } from './pages/Auth'
import { openChat, setDrawerConversation } from './lib/chat'
import { AgentDetailPage, AgentsPage } from './pages/Agents'
import { Home } from './pages/Home'
import { Maintenance } from './pages/Maintenance'
import { NotFound } from './pages/Misc'
import { UpdateDetailPage, UpdateRunPage, Updates } from './pages/Updates'
import { JobDetailPage } from './pages/Backups'
import { TaskEditorPage, TasksPage } from './pages/Tasks'
import { RepoNewPage, RepoPage } from './pages/Repos'
import { MachinePackagesPage } from './pages/SystemUpdates'
import { DeviceDetail, NetworkPage } from './pages/Network'
import { MonitorEditor } from './pages/MonitorEditor'
import { Settings } from './pages/Settings'
import { Incidents, MonitorDetail } from './pages/Uptime'
import { MonitorList } from './pages/MonitorList'
import { ContainerDetail, MachineDetail, Machines } from './pages/Machines'
import { RunDetail } from './pages/Runbooks'
import { ActivityPage } from './pages/Activity'
import { HouseReviewPage } from './pages/HouseReview'
import { MapPage } from './pages/Map'
import { SessionCtx, type Session } from './session'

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
  const { setLang } = useI18n()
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
    if (authed) return startLiveUpdates()
  }, [authed])

  const onLogin = useCallback(
    (user: User) => {
      if (user.language === 'es' || user.language === 'en') setLang(user.language)
      setBoot((b) => b && { ...b, authenticated: true, setupRequired: false, user })
      clearCache()
    },
    [setLang],
  )

  const session = useMemo<Session | null>(() => {
    if (!boot?.user) return null
    return {
      boot,
      user: boot.user,
      isAdmin: scopesOf(boot.user).includes('admin'),
      can: (scope) => scopesOf(boot.user!).includes(scope),
      logout: async () => {
        await api.post('/auth/logout').catch(() => {})
        setCsrf('')
        clearCache()
        setBoot((b) => b && { ...b, authenticated: false, user: undefined })
        navigate('/', true)
      },
      refresh: async () => {
        const b = await api.get<Bootstrap>('/bootstrap')
        setBoot(b)
      },
    }
  }, [boot])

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
      <Setup
        startAt={boot.setupRequired || isPreview() ? 'admin' : 'docker'}
        // Ask the server again: "boot" is from before the account existed and
        // still says the wizard is not completed. Not through load(), which
        // would take a failed request for a page without a server.
        onFinish={async () => {
          const b = await api.get<Bootstrap>('/bootstrap')
          setCsrf(b.csrf)
          setBoot(b)
          navigate('/', true)
        }}
      />
    )
  if (!authed || !session) return <Login boot={boot} onLogin={onLogin} />

  return (
    <SessionCtx.Provider value={session}>
      <Shell path={path}>
        <Routes path={path} />
      </Shell>
    </SessionCtx.Provider>
  )
}
