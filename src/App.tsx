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
import { ChatPage } from './pages/Chat'
import { AgentDetailPage, AgentsPage } from './pages/Agents'
import { Home } from './pages/Home'
import { Maintenance } from './pages/Maintenance'
import { More, NotFound } from './pages/Misc'
import { UpdateDetailPage, UpdateRunPage, Updates } from './pages/Updates'
import { JobDetailPage } from './pages/Backups'
import { TaskEditorPage, TasksPage } from './pages/Tasks'
import { RepoNewPage, RepoPage } from './pages/Repos'
import { MachinePackagesPage } from './pages/SystemUpdates'
import { DeviceDetail, NetworkPage } from './pages/Network'
import { MonitorEditor } from './pages/MonitorEditor'
import { Settings } from './pages/Settings'
import { Incidents, MonitorDetail, UptimeList } from './pages/Uptime'
import { ContainerDetail, MachineDetail, Machines } from './pages/Machines'
import { RunDetail } from './pages/Runbooks'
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

function Redirect({ to }: { to: string }) {
  useEffect(() => navigate(to, true), [to])
  return null
}

function Routes({ path }: { path: string }) {
  const [p, qs] = path.split('?')
  const query = useMemo(() => new URLSearchParams(qs ?? ''), [qs])
  let m: Record<string, string> | null
  if (p === '/') return <Home query={query} />
  if (p === '/uptime') return <UptimeList key={qs} query={query} />
  if (p === '/uptime/new') return <MonitorEditor query={query} />
  if (p === '/uptime/maintenance') return <Maintenance query={query} />
  if (p === '/uptime/incidents') return <Incidents />
  if ((m = match('/uptime/:id/edit', p))) return <MonitorEditor key={m.id} id={Number(m.id)} query={query} />
  if ((m = match('/uptime/:id', p))) return <MonitorDetail key={m.id} id={Number(m.id)} />
  if ((m = match('/settings/:section?', p))) return <Settings section={m.section} />
  if (p === '/machines') return <Machines />
  // Piloto and Agentes are one page since 3 Dec 2026; old links and ntfy clicks keep working.
  if (p === '/pilot') return <Redirect to="/agents" />
  if (p === '/agents') return <AgentsPage />
  if ((m = match('/agents/:id', p))) return <AgentDetailPage key={m.id} id={m.id} />
  // The runbooks page went into Agentes on 4 Dec 2026; a run keeps its page (incidents link to it).
  if (p === '/runbooks') return <Redirect to="/agents" />
  if ((m = match('/runbooks/runs/:id', p))) return <RunDetail key={m.id} id={Number(m.id)} />
  if ((m = match('/machines/:id', p))) return <MachineDetail key={m.id} id={Number(m.id)} query={query} />
  if ((m = match('/containers/:id', p))) return <ContainerDetail key={m.id} id={m.id} />
  if (p === '/network') return <NetworkPage key={qs} query={query} />
  if ((m = match('/network/:mac', p))) return <DeviceDetail key={m.mac} id={m.mac} />
  if (p === '/updates') return <Updates key={qs} query={query} />
  if ((m = match('/updates/runs/:id', p))) return <UpdateRunPage key={m.id} id={Number(m.id)} />
  if ((m = match('/updates/system/:id', p))) return <MachinePackagesPage key={m.id} id={Number(m.id)} />
  // Copias is the «Copias» filter of Tareas; old links keep working.
  if (p === '/backups') return <TasksPage key="backup" filter="backup" />
  if (p === '/tasks') return <TasksPage key={qs} filter={query.get('f')} />
  if (p === '/tasks/new') return <TaskEditorPage key={qs} plan={query.get('plan') === '1'} />
  if ((m = match('/tasks/:id/edit', p))) return <TaskEditorPage key={m.id} id={Number(m.id)} />
  if ((m = match('/jobs/:id', p))) return <JobDetailPage key={m.id} id={Number(m.id)} />
  if (p === '/repos/new') return <RepoNewPage />
  if ((m = match('/repos/:id', p))) return <RepoPage key={m.id} id={Number(m.id)} />
  if ((m = match('/backups/:id', p))) return <JobDetailPage key={m.id} id={Number(m.id)} />
  if ((m = match('/updates/:id', p))) return <UpdateDetailPage key={m.id} id={m.id} />
  if (p === '/chat') return <ChatPage id={null} />
  if ((m = match('/chat/:id', p))) return <ChatPage id={Number(m.id)} />
  if (p === '/more') return <More />
  return <NotFound />
}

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
        onFinish={(u) => {
          if (u) onLogin(u)
          else void session?.refresh()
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
