// Mirrors the contract in ARCHITECTURE.md ("API HTTP (v1)").
export type Status = 'up' | 'degraded' | 'down' | 'unknown' | 'maintenance' | 'paused' | 'off' | 'pending' | 'retired'
export type Role = 'admin' | 'viewer'
export const SCOPES = ['read', 'logs', 'restart', 'update', 'destructive', 'admin'] as const
export type Scope = (typeof SCOPES)[number]

export interface User {
  id: number
  username: string
  role: Role
  scopes: Scope[]
  totp: boolean
  language: string
}

export interface Bootstrap {
  setupRequired: boolean
  authenticated: boolean
  user?: User
  csrf?: string
  setupCompleted?: boolean
  /** Secure cookies requested over plain HTTP: the browser will drop the session cookie. */
  cookieWarning?: boolean
  demo: boolean
  airgap: boolean
  /** FARRANEST_READ_ONLY: the server refuses restarts, stops, updates, prunes and real runbook runs. */
  readOnly?: boolean
  version: string
  authMethods: { password: boolean; oidc: boolean; proxy: boolean }
}

export type Source = 'manual' | 'docker' | 'proxy' | 'systemd'

export interface Service {
  id: number
  name: string
  url: string
  group: string
  /** group as stored (untranslated), to group by. */
  groupKey?: string
  icon: string
  /** Address of the image a person gave it, instead of its icon; it changes with the image. */
  image?: string
  description: string
  source: Source
  sourceRef: string
  monitorId: number | null
  status: Status
  uptime24h: number | null
  latency: number[]
  order: number
  /** Pending update for this service's container (phase 5); null when up to date. */
  update?: { tag: string; change: UpdateChange; state: UpdateState } | null
  /** Phase 8: hidden from Inicio unless asked for with ?archived=1. */
  archived?: boolean
  /** Only in the answer of archiving: monitors that go on checking because the configuration file manages them. */
  keptMonitors?: string[]
  /** What its containers use now (its own plus its project's helpers); null without containers. */
  usage?: { cpuPct: number | null; memBytes: number | null; containers: string[] } | null
  /** The sign-in the proxy or the app itself asks for; provider is empty when the proxy's is not known. */
  login?: { provider: string; by: 'proxy' | 'app' } | null
  /** What a person says about it: a provider, "none", or empty to go by the container's label and the proxy. */
  loginSet?: string
}

export interface Discovered {
  id: number
  name: string
  url: string
  group: string
  icon: string
  source: Source
  sourceRef: string
  image?: string
  ports: string[]
  firstSeen: string
  /** Internal URL to check (Caddy upstream) when the public one sits behind forward_auth. */
  checkUrl?: string
  /** Why there is no HTTP check: a Docker port published only on the host's loopback. */
  noCheck?: string
  protected?: boolean
  unit?: string
}

export interface DiscoveryProvider {
  kind: 'docker' | 'systemd' | ProxyKind
  enabled: boolean
  endpoint: string
  status: 'ok' | 'error' | 'off'
  lastRun: string | null
  error?: string
  found: number
  user?: string
  hasSecret?: boolean
}

export type ProxyKind = 'caddyfile' | 'caddy-labels' | 'traefik-api' | 'traefik-labels' | 'npm'
export const proxyKinds: ProxyKind[] = ['caddyfile', 'caddy-labels', 'traefik-api', 'traefik-labels', 'npm']

export type MonitorType = 'http' | 'tcp' | 'ping' | 'dns' | 'docker' | 'tls' | 'domain' | 'push'

export interface Monitor {
  id: number
  name: string
  type: MonitorType
  target: string
  interval: number
  timeout: number
  retries: number
  retryInterval: number
  expectedStatus: string
  degradedCodes: number[]
  keyword?: string
  keywordMode?: 'present' | 'absent'
  jsonPath?: string
  jsonExpected?: string
  /** Machine whose agent makes the check; 0 or absent, Farranest itself. */
  checkFrom?: number
  dnsRecordType?: string
  dnsServer?: string
  dnsExpected?: string
  tlsWarnDays?: number
  /** Domain: first notice this many days before the registration ends; a second one goes out at 7. */
  domainWarnDays?: number
  /** Push: extra seconds after `interval` before a missing signal counts as a failure. */
  grace?: number
  ignoreTls?: boolean
  allowLoginPage?: boolean
  /** HTTP request; empty method is GET. Secret header values come back blank. */
  method?: string
  headers?: { name: string; value: string; secret?: boolean }[]
  body?: string
  auth?: '' | 'basic' | 'bearer'
  authUser?: string
  /** Write only: a new password or token. Left out (or blank) keeps the saved one. */
  authSecret?: string
  /** A password or token is saved; the API never returns it. */
  hasAuthSecret?: boolean
  pushUrl?: string
  parentIds: number[]
  serviceId: number | null
  paused: boolean
  notify: boolean
  tags: string[]
  status: Status
  statusSince: string
  lastCheck: string | null
  lastMessage: string
  latencyMs: number | null
  uptime24h: number | null
  uptime30d: number | null
  flapping: boolean
  suppressedBy: number | null
  certExpiresAt?: string
  /** Domain: when the registration ends, as read from the registry (RDAP). */
  domainExpiresAt?: string
  /** Phase 8: archived monitors aren't checked, don't alert and only list with ?archived=1. */
  archivedAt?: string | null
  /** Where the watched thing lives (through its container); read only. */
  place?: { machineId?: number; app?: string }
  /** Heading in the list; empty, that of its service or compose project. */
  group?: string
  /** Its entry in the configuration file, which manages it: read only here. */
  configKey?: string
}

export type MonitorInput = Omit<
  Monitor,
  | 'id'
  | 'status'
  | 'statusSince'
  | 'lastCheck'
  | 'lastMessage'
  | 'latencyMs'
  | 'uptime24h'
  | 'uptime30d'
  | 'flapping'
  | 'suppressedBy'
  | 'certExpiresAt'
  | 'domainExpiresAt'
  | 'hasAuthSecret'
  | 'pushUrl'
  | 'place'
  | 'configKey'
>

export interface Heartbeat {
  /** Epoch ms from the server; ISO accepted too. */
  t: string | number
  status: Status
  latency: number | null
  message: string
}

export type Range = '24h' | '7d' | '30d' | '1y'
export interface HistoryPoint {
  t: string | number
  latency: number | null
  min: number | null
  max: number | null
  up: number
  status: Status
}
export interface History {
  resolution: '5m' | '15m' | '1h' | '1d'
  points: HistoryPoint[]
}

export type IncidentKind = 'down' | 'degraded' | 'container_stopped' | 'restart_loop' | 'oom' | 'push_missing' | 'cert_expiring' | 'flapping'

export interface Incident {
  id: number
  kind?: IncidentKind
  monitorId: number
  monitorName: string
  status: 'down' | 'degraded'
  startedAt: string
  endedAt: string | null
  cause: 'check' | 'dependency' | 'self-network' | 'flapping'
  message: string
  notified: boolean
  suppressedBy: number | null
  remediations?: Remediation[]
  escalated?: boolean
  /** A person acknowledged it or silenced it until then: no more notices to people about it until it resolves. */
  ackedAt?: string | null
  ackedBy?: string
  silencedUntil?: string | null
  /** The vigilante agent's diagnosis, and its follow-up when its action didn't fix it. */
  diagnoses?: IncidentDiagnosis[]
}

export interface IncidentDiagnosis {
  kind: 'diagnosis' | 'follow_up'
  state: 'pending' | 'done' | 'failed'
  at: string
  summary: string
  cause: string
  confidence: string
  evidence: string[]
  /** Causes it checked and dropped, and what it read (Farranest's record, not the model's). */
  ruledOut?: string[]
  looked?: string[]
  recommendation: string
  /** The AI failed: when it is asked again if the incident is still open. */
  retryAt?: string | null
  /** What became of the action it asked for, in Farranest's words ('' = none). */
  action: string
  actionId: number | null
  model: string
  error: string
}

export interface Remediation {
  at: string
  actor: string
  action: string
  runId: number | null
  outcome: 'pending' | 'resolved' | 'unresolved'
  /** What was tried is a command a person approved. Only an administrator gets its text. */
  command?: { machine: string; text?: string; state: string; exitCode: number | null }
}

export interface Maintenance {
  id: number
  name: string
  monitorIds: number[]
  startsAt: string
  endsAt: string
  recurrence: 'none' | 'daily' | 'weekly'
  reason: string
  active?: boolean
  /** The run that covers now or the next one; for a repeat, not its first date. */
  nextStartsAt?: string
  nextEndsAt?: string
}

export interface UptimeSummary {
  total: number
  up: number
  degraded: number
  down: number
  unknown: number
  maintenance: number
  paused: number
  retired: number
  off: number
  uptime24h: number | null
  incidentsOpen: number
}

export type Severity = 'info' | 'warning' | 'critical'

/** What a channel receives and how its messages read; "" keeps the default. */
export interface NotifyRoute {
  minSeverity?: Severity | ''
  titleTemplate?: string
  bodyTemplate?: string
}

export interface NotificationSettings {
  ntfy: { enabled: boolean; server: string; topic: string; hasToken: boolean; token?: string; clickBaseUrl: string } & NotifyRoute
  webhook: { enabled: boolean; url: string; hasSecret: boolean; secret?: string; includeLogs?: boolean; logLines?: number; minSeverity?: Severity | '' }
  heartbeat: { enabled: boolean; url: string; interval: number }
  quietHours: { enabled: boolean; from: string; to: string }
  maintenanceNotices: boolean
  monthlyReport: boolean
  // url is only sent when the person types it; the server never returns it.
  shoutrrr: ({ id: string; name: string; enabled: boolean; scheme?: string; url?: string } & NotifyRoute)[]
  /** What the configuration file decides: read only here. */
  managed?: ManagedNotifications
}

export interface ManagedNotifications {
  quietHours: boolean
  ntfy: boolean
  /** Ids in shoutrrr. */
  channels?: string[]
}

/** GET /config-file */
export interface ConfigFileStatus {
  enabled: boolean
  path?: string
  /** error: the last good version stays in use. */
  state: 'off' | 'ok' | 'error'
  appliedAt?: string
  monitors: number
  managed: ManagedNotifications
  problems: { line?: number; entry?: string; message: string }[]
}

/** GET /system/new-version: empty unless the check is on in Settings › Outgoing connections. */
export interface NewVersion {
  enabled: boolean
  newer: boolean
  latest?: string
  url?: string
}

export interface Settings {
  general: { publicUrl: string; timezone: string; selfCheckTarget?: string; language?: 'en' | 'es' }
  airgap: boolean
  versionCheck: boolean
  metrics?: { enabled: boolean }
  selfBackup: { enabled: boolean; dir: string; everyHours: number; keep: number }
  weather: { enabled: boolean; latitude: number; longitude: number; label: string; units: 'metric' | 'imperial' }
  ai: { enabled: boolean; default: string | null; connections: AiConnection[]; source?: 'person' | 'auto' | null; autoFrom?: string | null }
  auth: {
    oidc: { enabled: boolean; issuer: string; clientId: string; createAccounts: boolean; hasSecret: boolean; secret?: string }
    proxy: { enabled: boolean; header: string; trustedIp: string; sameHost?: boolean; hasSecret?: boolean; secret?: string }
  }
  docker: { endpoint: string }
  proxmox: ProxmoxSettings
}

export interface Outbound {
  id: string
  destination: string
  purpose: string
  module: string
  optional: boolean
  enabled: boolean
  blockedByAirgap: boolean
  lastContact: string | null
  /** Proxy chosen from HTTP(S)_PROXY/NO_PROXY for this destination; null when direct. */
  proxy?: string | null
}

export interface WeatherWidget {
  available: boolean
  reason?: 'disabled' | 'airgap' | 'error'
  label: string
  units: 'metric' | 'imperial'
  current?: { temp: number; code: number; wind: number; humidity: number }
  daily?: { date: string; min: number; max: number; code: number }[]
}

export interface MachineSummary {
  id: number
  name: string
  status: Status
  cpu: number
  mem: number
  disk: number
  cpuSeries: number[]
}
export interface MachinesWidget {
  available: boolean
  machines: MachineSummary[]
}

/** What a person marked so that nothing changes it, or what it runs on, without asking. */
export interface HandsOff {
  kind: 'service' | 'container' | 'machine' | 'monitor'
  ref: string
  name: string
  at: string
  by: string
}

/** Something Farranest would add on its own and does not, because a person removed it. */
export interface IgnoredItem {
  kind: 'service' | 'container' | 'threshold'
  ref: string
  name: string
  machineId?: number
  machine?: string
  metric?: string
  target?: string
  severity?: 'warning' | 'critical'
  at: string
}

export interface AuditEntry {
  id: number
  at: string
  actor: string
  actorKind?: 'user' | 'apikey' | 'system'
  action: string
  target: string
  summary: string
  undoable: boolean
  undoneAt: string | null
}

export interface ApiKey {
  id: number
  name: string
  prefix: string
  scopes: Scope[]
  createdAt: string
  createdBy: string
  lastUsedAt: string | null
  expiresAt: string | null
}

export interface SessionInfo {
  id: string
  createdAt: string
  lastSeen: string
  ip: string
  userAgent: string
  current: boolean
}

export interface ApiErrorBody {
  error: string
  required?: string
  message?: string
  retryAfter?: number
}

// ---------- Phase 2: machines and containers (ARCHITECTURE.md, «Machines and farranest-agent») ----------
export type MachineStatus = 'up' | 'off' | 'down' | 'degraded' | 'pending'
export type Power = 'always' | 'intermittent'

// ---------- Public status page (website docs: «Public status page») ----------
export interface StatusPageItem {
  monitorId: number
  /** What visitors read instead of the monitor's name. */
  name: string
  group: string
}
export interface StatusPageSettings {
  enabled: boolean
  title: string
  items: StatusPageItem[]
  address: string
  listening: boolean
  listenError: string
}

// ---------- Proxmox VE, read through its API (website docs: «Proxmox VE») ----------
export interface ProxmoxSettings {
  enabled: boolean
  url: string
  tokenId: string
  hasSecret: boolean
  /** Only sent: omitted keeps the saved secret, "" clears it. */
  secret?: string
  fingerprint: string
  ca: string
}

export interface ProxmoxNode {
  name: string
  status: 'online' | 'offline' | 'unknown'
  cpuPct: number | null
  cores: number
  mem: number
  maxMem: number
  uptime: number
  monitorId?: number
  monitorStatus?: Status
}

export interface ProxmoxGuest {
  ref: string
  kind: 'qemu' | 'lxc'
  vmid: number
  name: string
  node: string
  status: string
  lock?: string
  cpuPct: number | null
  cores: number
  mem: number
  maxMem: number
  /** Proxmox does not report it for most VMs: 0 then. */
  disk: number
  maxDisk: number
  uptime: number
  tags: string[] | null
  template: boolean
  power: Power
  /** Nobody chose it: it is intermittent because powerMachine is. */
  powerInherited?: boolean
  /** The machine it follows; without powerInherited, one it does not follow because only its agent says it goes off now and then. */
  powerMachine?: string
  machineId?: number
  machineName?: string
  monitorId?: number
  monitorStatus?: Status
  monitorSince?: string
  reason?: string
}

export interface ProxmoxStorage {
  id: string
  name: string
  node: string
  type: string
  status: string
  used: number
  total: number
  shared: boolean
}

export interface ProxmoxView {
  /** refused: the token can do more than read, and Farranest will not use it.
   * insufficient: it cannot see the whole cluster; what it sees is checked, nothing out of sight is forgotten. */
  state: 'off' | 'ok' | 'error' | 'refused' | 'insufficient'
  error?: string
  excess: string[] | null
  missing: string[] | null
  version?: string
  lastRead: string | null
  /** The token lets Farranest start guests (VM.PowerMgmt). */
  canStart: boolean
  apiMonitorId?: number
  nodes: ProxmoxNode[] | null
  guests: ProxmoxGuest[] | null
  storage: ProxmoxStorage[] | null
  /** Machines left unlinked, or whose address others report too, for a reason a person can remove. */
  ambiguous: ProxmoxAmbiguity[]
}

export interface ProxmoxAmbiguity {
  machineId: number
  machineName: string
  /** mac, name: it fits several guests. machines: `others` report the guest's MAC address too.
   * contested: it is linked, and `others` report the guest's MAC address too. cards: the guest has its name and other network cards. */
  by: 'mac' | 'name' | 'machines' | 'contested' | 'cards'
  guests: { ref: string; name: string }[]
  others?: string[]
}

export interface ProxmoxTest {
  ok: boolean
  error?: string
  version?: string
  nodes: number
  guests: number
  excess: string[] | null
  missing: string[] | null
}

export interface Gpu {
  index: number
  vendor: 'amd' | 'nvidia'
  name: string
  busyPct: number | null
  vramUsed: number | null
  vramTotal: number | null
  gttUsed: number | null
  gttTotal: number | null
  powerW: number | null
  tempC: number | null
  stale: boolean
}

/** disabled: not allowed in its agent.yml. old: the agent doesn't know how. unsupported: the agent for Windows, which only measures. */
export type MachineChecks = 'ready' | 'disabled' | 'old' | 'unsupported' | 'offline'

export interface Machine {
  id: number
  name: string
  hostname: string
  os: string
  osVersion: string
  chassis: string
  arch: string
  agentVersion: string
  power: Power
  status: MachineStatus
  statusSince: string
  lastSeen: string | null
  uptimeSeconds: number | null
  local: boolean
  /** Whether its agent can make monitor checks. */
  checks: MachineChecks
  /** Whether Farranest can read inside it; disabled: allow.look is false in its agent.yml. */
  look: MachineChecks
  /** Whether Farranest can change its apps' files (allow.edit in its agent.yml). */
  edit: MachineChecks
  /** Whether it runs commands a person approves (allow.commands in its agent.yml). */
  commands: MachineChecks
  fingerprint: string
  /** A pending machine calls itself like this approved one. */
  sameNameAs?: string
  /** Lists its agent reports longer than Farranest keeps. */
  truncated?: ('containers' | 'units' | 'jobs' | 'disks')[]
  cpu: { pct: number | null; load1: number | null; cores: number; tempC: number | null }
  mem: { usedBytes: number; totalBytes: number; pct: number | null }
  swap: { usedBytes: number; totalBytes: number; pct: number | null }
  /** Percent of the time some task waited for memory; null where it isn't measured. */
  memPressurePct: number | null
  memPressureHour: { mean: number; max: number; minutes: number } | null
  disks: { mount: string; usedBytes: number; totalBytes: number; pct: number; readBps: number | null; writeBps: number | null }[]
  net: { rxBps: number | null; txBps: number | null }
  gpus: Gpu[]
  series: { cpu: number[]; mem: number[] }
  alerts: number
  /** The machine's own reachability check. */
  monitorId?: number | null
  // Disks with SMART; the full reading is at /machines/{id}/smart.
  smart?: SmartSummary[]
  /** The machine's thresholds, so the list colours meters like the detail page. */
  thresholds?: Threshold[]
}

export interface SmartSummary {
  id: string
  device: string
  model: string
  health: 'ok' | 'failed'
  tempC: number | null
  status: Status
  warnings?: string[]
}

export interface SmartAttr {
  id?: number
  name: string
  value?: number
  worst?: number
  thresh?: number
  raw: string
  failing?: 'now' | 'past'
  prefail?: boolean
}

export interface SmartDisk {
  id: string
  device: string
  type: 'sat' | 'scsi' | 'nvme' | 'mmc'
  model: string
  serial: string
  firmware: string
  capacityBytes: number
  rotationRpm: number | null
  health: 'ok' | 'failed'
  warnings?: string[]
  tempC: number | null
  powerOnHours: number | null
  powerCycles: number | null
  counters: Record<string, number>
  selfTest?: { type: string; result: string; passed: boolean; hours: number | null }
  attributes: SmartAttr[]
  updatedAt: string
  monitorId?: number
  status: Status
  message: string
  history: { t: number; tempC: number | null; counters: Record<string, number> | null }[]
}

export interface SmartView {
  disks: SmartDisk[]
  errors: string[]
}

export interface Container {
  id: string
  machineId: number
  name: string
  image: string
  state: 'running' | 'exited' | 'restarting' | 'paused' | 'created' | 'dead'
  health: 'healthy' | 'unhealthy' | 'starting' | null
  restartCount: number
  startedAt: string | null
  ports: string[]
  composeProject: string | null
  composeService: string | null
  serviceId: number | null
  monitorId: number | null
  cpuPct: number | null
  memBytes: number | null
  memLimitBytes: number | null
  netRxBps: number | null
  netTxBps: number | null
  /** Part of Farranest (farranest.self label). */
  self?: boolean
}

export interface Unit {
  name: string
  description: string
  activeState: 'active' | 'inactive' | 'failed' | 'activating' | 'deactivating' | 'reloading'
  subState: string
  since: string | null
  restarts: number
  mainPid: number | null
  ports: number[]
  restartable: boolean
}

export interface Threshold {
  id: number
  metric: string
  target: string | null
  above: number
  window: number
  severity: 'warning' | 'critical'
  enabled: boolean
  status: Status
}

export interface ReviewItem {
  id: number
  kind: 'added' | 'approval'
  resource: 'service' | 'monitor' | 'machine' | 'container' | 'unit' | 'route' | 'device' | 'action' | 'pilot'
  resourceId: number | string
  title: string
  summary: string
  createdAt: string
  actorKind: 'system'
  undoable: boolean
  /** A decision on it is being carried out (decidedBy decided it): no buttons, not counted as waiting. */
  deciding?: boolean
  decidedBy?: string
  /** Approving it runs a command: only from its card, with the whole command in view. */
  command?: boolean
}

export interface MetricSeries {
  resolution: string
  points: { t: string | number; v: Record<string, number | null> }[]
}

export interface Enrollment {
  token: string
  expiresAt: string
  // The public URL is http://: commands.linux and windows expect the script fetched by hand.
  insecure?: boolean
  commands: { linux: string; windows: string; compose: string }
}

// ---------- Phase 3: API, MCP, runbooks, approvals (ARCHITECTURE.md, «API») ----------
export interface OpenApiOperation {
  operationId?: string
  summary?: string
  description?: string
  tags?: string[]
  'x-farranest-scopes'?: string[]
}
export interface OpenApiDoc {
  openapi: string
  info: { title: string; version: string; description?: string }
  tags?: { name: string; description?: string }[]
  paths: Record<string, Partial<Record<'get' | 'post' | 'put' | 'patch' | 'delete', OpenApiOperation>>>
}

export interface McpTool {
  name: string
  title: string
  description: string
  scopes: string[]
  readOnly: boolean
  destructive: boolean
}

export type RunStatus = 'running' | 'succeeded' | 'failed'
export type StepStatus = 'pending' | 'running' | 'ok' | 'failed' | 'skipped'

export interface RunStep {
  index: number
  type: string
  summary: string
  status: StepStatus
  startedAt: string | null
  endedAt: string | null
  message: string
}

export interface Run {
  id: number
  runbookId: string
  runbookName: string
  actor: string
  actorKind: 'user' | 'apikey' | 'system'
  dryRun: boolean
  incidentId: number | null
  status: RunStatus
  startedAt: string
  endedAt: string | null
  steps: RunStep[]
}

export interface Approval {
  id: number
  action: string
  summary: string
  /** What to look at before deciding, like a task's script diff. */
  detail?: string
  requestedBy: string
  requestedAt: string
  expiresAt: string
  status: 'pending' | 'approved' | 'rejected' | 'expired' | 'failed'
  decidedBy: string | null
  decidedAt: string | null
  result: string | null
}

// ---------- Phase 4: network devices (ARCHITECTURE.md, «Network scanner») ----------
export interface DeviceIp {
  ip: string
  firstSeen: string
  lastSeen: string
}

export interface Device {
  mac: string
  ip: string
  ips: DeviceIp[]
  vendor: string
  random: boolean
  hostname: string
  names: { mdns?: string; netbios?: string; dns?: string }
  name: string
  notes: string
  group: string
  known: boolean
  muted: boolean
  watch: boolean
  awaySince: string | null
  online: boolean
  firstSeen: string
  lastSeen: string
  rttMs: number | null
  via: string[]
  new: boolean
}

export interface ScannerStatus {
  connected: boolean
  version: string
  lastScan: { startedAt: string; endedAt: string; devices: number; errors: string[] } | null
  subnets: string[]
  interfaces: { name: string; cidr: string; mac: string }[]
  interval: number
}

/** A diagram of the homelab map (GET /map): "overview", "machine-<slug>" or one an agent added. */
export interface MapDiagram {
  name: string
  type: string
  title: string
  generatedAt: string
  by: 'rules' | 'ai'
  model?: string
  story: boolean
}

export interface MapRun {
  at: string
  scope: 'auto' | 'changed' | 'one' | 'all'
  by: 'rules' | 'ai'
  model?: string
  tokens: number
  durationMs: number
  affected?: string[]
  redone?: string[]
  summary?: string
  error?: string
  instructions?: string
}

/** GET /map/summary: the map in a few lines (internal/diagrams/summary.go). */
export interface MapSummary {
  machines: MapMachine[]
  router: boolean
  routes: number
  devices: number
}

export interface MapMachine {
  id: number
  name: string
  ip?: string
  os?: string
  status: string
  /** The machine's own diagram, for Infrastructure › Map?d=…; absent when it has none. */
  diagram?: string
  containers: number
  units: number
  services: number
  groups: { label: string; apps: string[] }[]
  native: string[]
  problems: { name: string; status: Status; text?: string }[]
}

/** A diagram that could not be redrawn while the others were kept. */
export interface MapFailure {
  name: string
  title?: string
  reason: 'refused' | 'model' | 'renderer' | 'rejected' | 'noAi'
  /** It existed before: what is shown is the earlier version. */
  kept: boolean
}

export interface MapState {
  diagrams: MapDiagram[]
  renderer: { available: boolean; version?: string }
  ai: boolean
  running: boolean
  pending: boolean
  /** When the agent's next daily pass draws the pending changes; null = right away, or without AI. */
  next: string | null
  lang: 'en' | 'es'
  last: MapRun | null
  failed: MapFailure[] | null
  /** Apps and routes no diagram shows while one has failed. */
  missing: string[] | null
  maxInstructions: number
}

export type HouseFindingKind =
  | 'disk_fills'
  | 'backup_untested'
  | 'backup_shrunk'
  | 'cert_expiring'
  | 'restarts'
  | 'log_errors'
  | 'memory_limit'
  | 'broken_connection'
  | 'monitor_orphan'
  | 'no_backup'
  | 'no_monitor'

/** Something the house review found: one row per kind and resource while it lasts. */
export interface HouseFinding {
  id: number
  kind: HouseFindingKind
  resource: string
  machineId?: number
  name: string
  link: string
  /** 2 = a matter of days. */
  level: number
  title: string
  detail: string
  /** The line of a log it was read in. */
  proof?: string
  /** Empty = the agent has not judged it. */
  verdict: '' | 'tell' | 'aside'
  why?: string
  todo?: string
  action?: string
  actionId?: number
  firstSeen: string
  lastSeen: string
  notifiedAt?: string
  knownAt?: string
  knownBy?: string
  endedAt?: string
  /** The permission this session lacks to see proof, why and todo. */
  needsScope?: string
}

export interface HouseReviewState {
  ai: boolean
  running: boolean
  /** null = without a model, or only on request. */
  next: string | null
  last: {
    at: string
    durationMs: number
    by: 'schedule' | 'person'
    machines: number
    containers: number
    /** What could not be looked at. No kinds = everything; no machine = the whole house; no names = the machine itself. */
    unread: { kinds: string[]; machine: string; names: string[]; why: string }[]
    parts: number
    failed: number
    found: number
    new: number
    discarded: number
    tokens: number
    model?: string
    error?: string
  } | null
  findings: HouseFinding[]
  /** Those that went away in the last week. */
  ended: HouseFinding[]
}

export interface NetworkSettings {
  subnets: string[]
  interval: number
  dnsServer: string
  alertUnknown: boolean
  alertRandom: boolean
  awayMinutes: number
}

export interface DeviceTimeline {
  from: string
  to: string
  periods: { state: 'present' | 'away'; start: string; end: string }[]
  events: { at: string; kind: 'away' | 'back' | 'ip'; ip: string; prevIp: string }[]
}

export interface DevicesWidget {
  total: number
  online: number
  unknown: number
  new: Device[]
}

// ---------- Phase 5: updates (ARCHITECTURE.md, «Container updates») ----------
export type UpdateChange = 'digest' | 'patch' | 'minor' | 'major' | 'other'
export type UpdateState =
  | 'up_to_date'
  | 'available'
  | 'waiting_age'
  | 'skipped'
  | 'awaiting_approval'
  | 'scheduled'
  | 'in_progress'
  | 'failed'
  | 'pinned'
  | 'rate_limited'
  | 'error'
  | 'disabled'
export type UpdateMode = 'commit' | 'pr' | 'pr_automerge'
export type AutoLevel = 'none' | 'digest' | 'patch' | 'minor' | 'major'

export interface UpdateStrategy {
  kind: 'digest' | 'semver' | 'pattern' | 'pinned'
  constraint?: string
  pattern?: string
  auto: AutoLevel
  minAgeDays: number
  /** One major version at a time, asked by a person. */
  oneMajor?: boolean
  source: 'inferred' | 'label' | 'person'
  reason?: string
}

export interface Assessment {
  summary: string
  risk: 'low' | 'medium' | 'high'
  breaking: string[]
  migrations: string[]
  newEnv: string[]
  by: 'heuristic' | 'ai'
}

/** The update changes the major version of a database: what a person reads before applying it. */
export interface UpdateDatabase {
  engine: string
  from?: string
  to?: string
  why: string
  text: string
  doc: string
  /** Farranest can't copy its data first, so it doesn't apply it. */
  noCopy?: boolean
}

export interface UpdateItem {
  containerId: string
  name: string
  machineId: number
  image: string
  currentTag: string
  currentDigest: string
  service: { id: number; name: string } | null
  strategy: UpdateStrategy
  source: 'gitops' | 'compose' | 'inplace'
  repo: { repo: string; branch: string; path: string; mode: UpdateMode } | null
  /** Third-party app: the compose file on its machine that Farranest changes. */
  compose?: { path: string; service: string; line: number } | null
  available: { tag: string; digest: string; created: string; ageDays: number; change: UpdateChange; database?: UpdateDatabase } | null
  /** Newest version in the registry that its strategy keeps out (a 0.x minor, a major): shown, applied only by a person. */
  /** held: why a major waits for a person while the current major's versions go on. */
  beyond?: { tag: string; change: UpdateChange; held?: string; database?: UpdateDatabase } | null
  /** The mandatory version before the newest one (target); missing: the registry doesn't have it. */
  stop?: { tag?: string; target: string; left: number; missing?: string; text: string } | null
  /** The rule its image is born with: one major at a time, or specific versions. */
  stopRule?: { kind: 'major' | 'versions'; doc: string } | null
  eligibleAt: string | null
  assessment: Assessment | null
  notesUrl: string | null
  state: UpdateState
  lastCheck: string | null
  retryAt: string | null
  error: string | null
  runId: number | null
  /** Policy extras (optional in the item; edited through PUT …/policy). */
  verifySeconds?: number | null
}

export type UpdateRunState =
  | 'planned'
  | 'awaiting_approval'
  | 'hook'
  | 'applying'
  | 'pr_open'
  | 'deploying'
  | 'verifying'
  | 'succeeded'
  | 'failed'
  | 'reverted'
  | 'revert_failed'

export interface UpdateRun {
  id: number
  containerId: string
  name: string
  from: { tag: string; digest: string }
  to: { tag: string; digest: string }
  mode: UpdateMode | 'inplace' | 'compose'
  actor: string
  actorKind: 'user' | 'apikey' | 'system'
  state: UpdateRunState
  startedAt: string
  endedAt: string | null
  assessment: Assessment | null
  notesUrl: string | null
  commit: { sha: string; url: string } | null
  pr: { number: number; url: string; state: string } | null
  revertCommit: { sha: string; url: string } | null
  steps: { name: string; status: 'pending' | 'running' | 'ok' | 'failed' | 'skipped'; at: string | null; message: string }[]
  diagnosis: string | null
  /** Seconds of the verification window, when known (for the countdown). */
  verifySeconds?: number
  /** The AI fix proposal for a failed run, if any (phase 6). */
  fix?: { id: number; state: UpdateFixState } | null
  /** Set on the run that carries a fix's PR. */
  fixId?: number
  /** Ended without changing anything: the tag moved to another image after the check. */
  superseded?: boolean
}

export interface UpdateDetail extends UpdateItem {
  history: UpdateRun[]
}

export interface UpdateWindow {
  days: number[]
  from: string
  to: string
}

export type GitProvider = 'gitea' | 'github'

export interface UpdateSettings {
  enabled: boolean
  checkEveryMinutes: number
  windows: UpdateWindow[]
  minAgeDays: number
  verifySeconds: number
  deployTimeoutSeconds: number
  defaultMode: UpdateMode
  git: { provider: GitProvider; url: string; hasToken: boolean; token?: string; repos: { repo: string; branch: string; hostPath: string; repoPath: string }[] }
  registries: { host: string; username: string; hasPassword: boolean; password?: string }[]
  releaseNotes: { github: boolean; hasGithubToken: boolean; githubToken?: string }
  inPlace: boolean
}

export interface UpdatesWidget {
  available: number
  awaiting: number
  inProgress: number
  items: UpdateItem[]
}

// ---------- Phase 6: chat with AI (ARCHITECTURE.md, «Chat») ----------

export interface ChatStatus {
  enabled: boolean
  provider: 'openai' | 'anthropic' | 'claude-code' | 'demo' | null
  model: string
  /** Host only. */
  endpoint: string
  source: 'person' | 'auto' | null
  reason: null | 'disabled' | 'not_configured' | 'airgap' | 'no_binary'
  /** The tools this user can use. */
  tools: { name: string; title: string; effect: boolean; destructive: boolean }[]
}

/** What the AI server is doing now (only RustingStrata says; otherwise null). */
export interface AiServerStats {
  model: string
  loading: boolean
  /** Replies being generated, ours included. */
  busy: number
  slots: number
  tokensPerSec: number
  prefillMs: number
  cachedPct: number
  vramUsed: number
  vramTotal: number
  device: string
}

export interface ChatConversation {
  id: number
  title: string
  createdAt: string
  updatedAt: string
  /** Confirmation cards not decided yet. */
  pending: number
  /** An answer is under way. */
  running: boolean
}

export interface ChatCommand {
  machine: string
  /** What the machine says it is called: nobody changes it from Farranest. */
  hostname: string
  /** Beginning of the fingerprint of its agent's key. */
  fingerprint: string
  user: string
  /** The command, with what can't be seen written out. */
  shown: string
  odd: boolean
  sha256: string
  /** Names of what is marked as hands off on that machine. */
  handsOff: string[]
  /** How long it may take. */
  minutes: number
}

/** How an approved command ended. */
export interface CommandEnd {
  state: string
  exitCode: number | null
  seconds: number
  /** null when it is no longer kept. */
  output: string | null
  /** Bytes left out of the output. */
  dropped: number
  /** The output lacks a part that was left out for the AI. */
  cut?: boolean
}

export interface ChatAction {
  /** 0 when it was done without a card. */
  id: number
  /** Written by Farranest from the tool and its arguments, never by the model. */
  description: string
  /** The turn had already read untrusted data (logs, names…). */
  tainted: boolean
  /** An earlier change on the same thing was cut: nobody knows whether it was done. */
  unsure?: boolean
  /** Names of what the arguments point at with an id, by argument. */
  names?: Record<string, string>
  /** What to know of the change of a file, whose diff is in the description. */
  why?: string
  /** What Farranest itself knows of a command that waits for a person. */
  command?: ChatCommand
  /** How that command ended. */
  end?: CommandEnd
  decidedAt: string | null
  result: string | null
  /** Only when what was done can be undone. */
  undo?: { auditId: number; undoneAt: string | null }
}

export type ChatToolState = 'running' | 'ran' | 'failed' | 'pending' | 'confirmed' | 'stopped' | 'rejected' | 'expired' | 'approval' | 'interrupted'

export interface ChatToolCall {
  id: string
  name: string
  title: string
  args: Record<string, unknown>
  effect: boolean
  destructive: boolean
  /** It deletes something and cannot be undone. */
  final?: boolean
  state: ChatToolState
  /** Written by Farranest: «12 servicios», «Error 403: …». */
  summary: string
  untrusted: boolean
  /** args are what an outside server received, already without secrets or names of the house. */
  sent?: boolean
  action: ChatAction | null
  /** What a change acts on: «container:1:jellyfin», «monitor:12». */
  targets?: string[]
}

export interface ChatMessage {
  id: number
  /** queued: written with an answer under way, which has not read it yet. */
  role: 'user' | 'assistant' | 'queued'
  text: string
  createdAt: string
  tools: ChatToolCall[]
  error: string | null
  /** error says the person stopped it: nothing failed. */
  stopped: boolean
}

/** The answer under way, as it was when the conversation was read. */
export interface ChatTurnState {
  id: number
  /** Last event in what was read; the ones to come have a higher one. */
  seq: number
  elapsedMs: number
  stopping: boolean
}

export interface ChatConversationDetail extends ChatConversation {
  messages: ChatMessage[]
  turn: ChatTurnState | null
}

export type ChatEvent =
  | { event: 'message'; data: { message: ChatMessage; /** The queued message it was. */ replaces?: number } }
  | { event: 'delta'; data: { messageId: number; text: string } }
  | { event: 'tool'; data: { messageId: number; call: ChatToolCall } }
  | { event: 'confirm'; data: { messageId: number; call: ChatToolCall } }
  | { event: 'error'; data: { message: string } }
  | { event: 'stopping'; data: object }
  | { event: 'done'; data: { conversation: ChatConversation; awaiting: boolean } }

/** The chat-turn event of /events: one step of an answer under way, only for the person who asked. */
export type ChatTurnEvent = ChatEvent & { conversationId: number; turn: number; seq: number }

export interface AiTestResult {
  ok: boolean
  model: string
  latencyMs: number
  tools: boolean
  at?: string
  error?: string
}

export type AiProvider = 'openai' | 'anthropic' | 'claude-code'

/** What fixed a problem of a monitor (Settings › Memory). */
export interface Note {
  id: number
  monitorId: number
  monitorName: string
  symptom: string
  cause: string
  proof: string
  fix: string
  checked: string
  /** A person's own words, in place of the fields above. */
  text: string
  origin: 'agent' | 'person'
  state: 'active' | 'proposed' | 'doubtful'
  incidentId: number | null
  createdAt: string
  updatedAt: string
  usedAt: string | null
  uses: number
}

/** A skill the notes add up to, waiting for a person. */
export interface LearnedSkill {
  name: string
  text: string
  monitors: string[]
}

/** A guide the assistants read (Settings › Skills). */
export interface Skill {
  name: string
  description: string
  origin: 'builtin' | 'own'
  /** The whole SKILL.md, header included. */
  text: string
  /** False: the file couldn't be read or shown, so deleting or replacing it can't be undone. */
  whole: boolean
  enabled: boolean
  /** Yours, used instead of the included one of the same name. */
  replaces: boolean
  /** Why it isn't used; empty when it is right. */
  error: string
}

/** A tool as its server describes it. All of it is outside text. */
export interface OutsideDefinition {
  name: string
  title: string
  description: string
  schema: Record<string, unknown> | null
  readOnly: boolean
}

export interface OutsideTool {
  name: string
  /** Its name for the agents: «web__search». */
  alias: string
  state: 'off' | 'on' | 'changed' | 'gone' | 'tooBig'
  agents: string[]
  /** What the person saw, to approve that and nothing else. */
  mark: string
  now?: OutsideDefinition
  approved?: OutsideDefinition
}

/** Somebody else's MCP server. Its token and headers never come back. */
export interface OutsideServer {
  id: number
  name: string
  slug: string
  url: string
  /** It is in the home network. */
  home: boolean
  hasToken: boolean
  headers: string[]
  checkedAt: number
  error: string
  tools: OutsideTool[]
}

export interface OutsideServers {
  servers: OutsideServer[]
  /** The agents that may use a tool that only reads, and one that changes something. */
  canRead: string[]
  canChange: string[]
}

/** A connection of Settings › AI. Its key never comes back: only hasKey. */
export interface AiConnection {
  id: string
  name: string
  provider: AiProvider
  baseUrl: string
  model: string
  hasKey: boolean
  /** claude-code and the CLI isn't on the server: Farranest never ships it. */
  noBinary: boolean
  /** The agents that didn't choose another use it. */
  default: boolean
  /** The last «Probar»; null after a change. */
  test: AiTestResult | null
  /** Ids of the agents that chose it (only in /settings/ai/connections). */
  agents?: string[]
}

export type UpdateFixState = 'proposed' | 'pr_open' | 'merged' | 'closed' | 'discarded' | 'failed' | 'applying' | 'applied'

export interface UpdateFix {
  id: number
  runId: number
  containerId: string
  state: UpdateFixState
  explanation: string
  confidence: 'low' | 'medium' | 'high'
  model: string
  files: { path: string; kind: 'compose' | 'env'; diff: { op: ' ' | '-' | '+'; text: string }[] }[]
  pr: { number: number; url: string; state: string } | null
  /** The run that opens the PR and deploys and verifies it once merged. */
  prRunId: number | null
  createdAt: string
  error: string | null
}

// ---------- Phase 8: autopilot ----------
export type PilotMode = 'auto' | 'ask' | 'never'
export const PILOT_ACTIONS = ['services.accept', 'services.classify', 'devices.name', 'thresholds.tune', 'updates.patch', 'runbooks.on_alert', 'guests.start', 'updates.revert', 'monitors.fix', 'config.edit', 'command.run', 'monitors.archive'] as const
export type PilotActionId = (typeof PILOT_ACTIONS)[number]

export interface PilotPolicy {
  id: string
  title: string
  description: string
  mode: PilotMode
  default: PilotMode
  locked: boolean
  lockedReason: string | null
  reversible: boolean
}

export interface PilotDigestSettings {
  daily: boolean
  weekly: boolean
  /** "08:00", local time */
  at: string
  /** 1 (Monday) … 7 (Sunday) */
  weekday: number
}

export interface PilotStatus {
  paused: boolean
  maxPerHour: number
  usedThisHour: number
  useAI: boolean
  allowExternalAI: boolean
  ai: { available: boolean; local: boolean; model: string | null }
  policies: PilotPolicy[]
  digest: PilotDigestSettings & { lastDailyAt: string | null; lastWeeklyAt: string | null }
  counts: { today: number; week: number; awaiting: number; failed: number }
}

export interface PilotSettingsInput {
  paused?: boolean
  maxPerHour?: number
  useAI?: boolean
  allowExternalAI?: boolean
  policies?: Record<string, PilotMode>
  digest?: Partial<PilotDigestSettings>
}

export type PilotActionState = 'applying' | 'verifying' | 'done' | 'failed' | 'undone' | 'awaiting' | 'rejected' | 'skipped'

export interface PilotAction {
  id: number
  action: string
  target: string
  title: string
  reason: string
  /** rule; ai: a rule with the AI's suggestion; agent:<id>: an agent asked for it. */
  source: 'rule' | 'ai' | `agent:${string}`
  mode: 'auto' | 'ask'
  state: PilotActionState
  note: string | null
  createdAt: string
  appliedAt: string | null
  verifiedAt: string | null
  result: string | null
  undoable: boolean
  reviewId: number | null
  /** Path inside the web app ("/uptime/12"). */
  link: string | null
}

/** A command an agent proposed with nobody there, looked at again now. */
export interface PilotCommand {
  id: number
  state: PilotActionState
  /** Why it no longer waits. */
  result: string | null
  machineId: number
  why: string
  command: string
  /** null when it can't be run now: refused says why. */
  card: (ChatCommand & { seen: string }) | null
  refused: string
  /** Error code of refused. */
  refusedCode: string
  /** Set once it ran. */
  end: CommandEnd | null
}

export interface PilotDigest {
  period: 'day' | 'week'
  from: string
  to: string
  text: string
  empty: boolean
  changes: { at: string; summary: string }[]
  actions: PilotAction[]
  awaiting: { id: number; title: string }[]
  incidents: { id: number; monitorName: string; startedAt: string; endedAt: string | null }[]
}

// ---------- backups and system packages ----------

export type JobResult = 'ok' | 'warning' | 'failed' | 'running'

export interface ResticStats {
  snapshots: number
  files: number
  processedBytes: number
  addedBytes: number
  storedBytes: number
}

export interface JobRun {
  id: string
  start: number
  end?: number
  result: JobResult
  /** From the job's own log: untrusted. */
  message?: string
  restic?: ResticStats
  /** Date of the newest backup a copy saw in its repository. */
  copied?: number
}

export interface Job {
  id: number
  machineId: number
  machineName: string
  machineStatus: string
  jobId: string
  kind: 'backup' | 'update' | 'task'
  source: 'systemd' | 'pve' | 'pbs' | 'farranest'
  tool: string
  title: string
  unit?: string
  schedule?: string
  next?: number
  runnable: boolean
  /** The Farranest task this job runs; absent for jobs Farranest only reads. */
  task?: string
  taskId?: number
  periodSec: number
  usualSec: number
  seenAt: string
  monitorId?: number
  status: Status
  message: string
  last: JobRun | null
  lastOk: JobRun | null
  runs: JobRun[]
  /** Backups that save to several repositories: what each one has, the main one first. */
  places?: BackupPlace[]
  /** Update jobs: the reviewer's newest «before» and «after» (detail only). */
  reviews?: UpdateReview[]
}

export interface UpdateReview {
  runId: string
  phase: 'before' | 'after'
  verdict: 'ok' | 'review' | 'problem'
  text: string
  by: 'ai' | 'rules'
  at: string
}

export interface BackupGroup {
  ns?: string
  type: 'vm' | 'ct' | 'host'
  id: string
  count: number
  first: number
  last: number
}

export interface BackupStore {
  kind: 'pbs'
  name: string
  path: string
  totalBytes: number
  usedBytes: number
  gc?: { at: number; indexBytes: number; diskBytes: number; removedBytes: number; pendingBytes: number; stillBad: number }
  groups: BackupGroup[]
  machineId: number
  machineName: string
  updatedAt: string
}

export interface BackupsView {
  jobs: Job[]
  stores: BackupStore[]
  errors: Record<string, string[]>
}

export interface AptRun {
  start: number
  end?: number
  command: string
  requestedBy?: string
  upgraded: number
  installed: number
  removed: number
  packages: string[] | null
  error?: string
}

export interface PendingPkg {
  name: string
  from?: string
  to: string
  origin: string
  security: boolean
}

export interface MachinePackages {
  machineId: number
  machineName: string
  machineStatus: string
  os: string
  osVersion: string
  updatedAt: string
  reported: boolean
  manager?: string
  listsAt?: number
  pending: number
  security: number
  rebootRequired: boolean
  kernel: { running: string; newest: string }
  lastRun: AptRun | null
  updateJobs: Job[]
}

export interface MachinePackagesDetail extends MachinePackages {
  pendingPkgs: PendingPkg[]
  rebootPkgs: string[]
  history: AptRun[]
  errors: string[]
}

export type TaskKind = 'backup' | 'update' | 'task'

export interface TaskDef {
  name: string
  title: string
  kind: TaskKind
  schedule: string
  persistent?: boolean
  enabled: boolean
  timeout?: string
  requires?: string[]
  /** Paths whose mounts must be up (RequiresMountsFor=). */
  requiresMounts?: string[]
  script: string
  /** Hand-made .service this task takes over: what started it (timer, .path, boot) stops when the task is applied. */
  replaces?: string
  /** A backup defined by what it saves: Farranest writes the script from it. */
  plan?: BackupPlan | null
}

export interface BackupPlace {
  repoId: number
  repoName: string
  primary: boolean
  jobId?: number
  status: Status
  /** When the newest good backup in it was made (not copied). */
  goodAt?: number
}

export interface BackupPlan {
  repo: number
  /** Other repositories that get a copy of each snapshot. The script is Farranest's. */
  copyTo?: { repo: number; script?: string }[]
  tag: string
  paths: string[]
  exclude?: string[]
  /** Live SQLite databases: copied with SQLite's backup API and checked; the copy is saved. */
  sqlite?: string[]
  /** Files every new snapshot must have. */
  required?: string[]
  keep: { daily?: number; weekly?: number; monthly?: number; yearly?: number }
  /** ISO weekday (1–7) when the check reads all the data; 0 never. */
  readDataOn?: number
  /** Share (1–99 %) read back that day; 0 all of it. */
  readDataPct?: number
  /** ISO weekday (1–7) when forget also prunes; 0 every run. */
  pruneOn?: number
  waitLock?: string
  /** Bash run as root before the copy. */
  before?: string
}

export interface Task extends TaskDef {
  id: number
  machineId: number
  machineName: string
  machineStatus: string
  version: number
  applied: boolean
  applyError?: string
  /** Its script runs restic init when it can't read the repository. */
  createsRepo?: boolean
  updatedBy: string
  updatedAt: string
  jobId?: number
}

export interface TaskVersion {
  version: number
  by: string
  at: string
  def?: TaskDef
}

export interface TaskDetail {
  task: Task
  versions: TaskVersion[]
}


// ---------- restic repositories ----------

export interface ResticSnapshot {
  id: string
  shortId: string
  time: number
  hostname: string
  tags?: string[]
  paths: string[]
  summary?: { filesNew: number; filesChanged: number; totalFiles: number; totalBytes: number; dataAdded: number; dataAddedPacked: number; durationMs: number }
}

export interface ResticNode {
  name: string
  type: string
  path: string
  size: number
  mtime: number
}

export interface RepoOp {
  id: string
  state: 'running' | 'done' | 'failed'
  started: string
  ended?: string
  error?: string
  by: string
  check?: { ok: boolean; unlocked?: boolean; output: string }
  restore?: { target: string; files: number; bytes: number }
  args?: { snapshot?: string; include?: string[] }
}

export interface Repo {
  id: number
  machineId: number
  machineName: string
  name: string
  url: string
  passwordFile: string
  options: string[]
  lock?: string
  stats: { totalSize: number; totalUncompressedSize: number; compressionRatio: number; snapshots: number } | null
  snapshots: number
  lastSnapshot: ResticSnapshot | null
  readAt: string | null
  readError?: string
  check: RepoOp | null
  restores: RepoOp[]
  refreshing: boolean
}

// ---------- AI agents and their profiles ----------

/** The connection of Settings › AI an agent uses. */
export interface AgentModel {
  /** Settings › AI is on (the switch applies to every agent). */
  enabled: boolean
  /** Its id; null: there is no connection yet. */
  connection: string | null
  connectionName: string
  /** The agent chose it; otherwise it follows the default. */
  chosen: boolean
  /** It is Farranest's default connection. */
  default: boolean
  /** Another model on that connection. */
  ownModel: boolean
  provider: string
  baseUrl: string
  model: string
  hasKey: boolean
  /** claude-code and the CLI isn't on the server. */
  noBinary: boolean
}

export interface AgentMode {
  id: string
  title: string
  when: string
  output: string
  maxTokens: number
  /** Fixed part of the prompt of this mode: which mode, shape of the answer, untrusted-data rules. */
  contract: string
  /** Tools it reads with during the call (as «agent:<id>», with its profile's permissions). */
  tools: string[]
  /** Effect tools it may ask for: they become the pilot's action, never run directly. */
  effects: string[]
}

/** A tool an agent's call used; note says why it was refused or failed ('' = fine). */
export interface AgentToolUse {
  tool: string
  note?: string
}

/** One call of an agent, or a person's correction of one. */
export interface AgentActivity {
  type: 'call' | 'correction'
  id: number
  at: string
  mode: string
  /** What it was about; for a correction, what the person did. */
  subject: string
  /** Route of the web ('' = none). */
  link: string
  /** Model used; «rules» when Farranest's rules decided without the AI. */
  model: string
  durationMs: number
  verdict: string
  error: string
  tools: AgentToolUse[]
  /** The action it asked the pilot for, in Farranest's words ('' = none). */
  action: string
  /** The pilot's action (journal and approval), null = none or refused. */
  actionId: number | null
  /** Tokens the call spent, as the API counted them (0 = not told). */
  tokens: number
  /** They count towards the monthly budget (a paid model). */
  paid: boolean
  /** A person corrected this call later. */
  corrected: boolean
  by: string
  kind: string
  activityId: number | null
}

export interface AgentActivityCounts {
  today: number
  week: number
  errors: number
  corrections: number
  /** Calls today that asked the pilot for an action. */
  actions: number
  last: AgentActivity | null
}

/** The pilot's policy of the agent's actions, in the agent's words. */
export type AgentAutonomy = 'ask' | 'auto' | 'never'

export interface AgentActs {
  /** The pilot's action ids its effects become (e.g. runbooks.on_alert). */
  actions: string[]
  /** The policy of each action. */
  policies: Record<string, AgentAutonomy>
  /** The policies differ: the agent's autonomy is then only the most careful one. */
  mixed: boolean
  /** Its last automatic actions failed in a row: it proposes until a person releases the brake. */
  brakedSince: string | null
}

/** What an agent settles on its own; policy is the pilot's, for the kinds that follow it. */
export interface AgentDecides {
  kind: 'restarts' | 'applies' | 'verdicts' | 'diagrams' | 'confirm'
  policy: AgentAutonomy | null
}

export interface AgentBudget {
  /** Tokens a month on a paid model; 0 = no limit. */
  tokens: number
  /** Spent this month on paid models. */
  spent: number
  /** The model it uses now is paid (Anthropic, or a server outside home). */
  paid: boolean
}

export interface AgentSchedule {
  /** It may work once a day; otherwise it answers what has just happened. */
  canWait: boolean
  /** "HH:MM" in the installation's time zone; "" = right away. */
  dailyAt: string
  /** When the next daily pass goes out; null = none is waiting for its time. */
  next: string | null
}

/** "" = the server decides. */
export type AgentReasoning = '' | 'low' | 'high'

export interface AgentSummary {
  id: string
  title: string
  purpose: string
  toolsNote: string
  tools: string[]
  modes: AgentMode[]
  model: AgentModel
  /** null: the agent doesn't act. */
  autonomy: AgentAutonomy | null
  acts: AgentActs | null
  decides: AgentDecides | null
  budget: AgentBudget
  schedule: AgentSchedule
  reasoning: AgentReasoning
  modified: boolean
  version: number
  updatedBy: string | null
  updatedAt: string | null
  activity: AgentActivityCounts
}

export interface AgentVersion {
  version: number
  by: string
  at: string
  note: string
  original: boolean
  /** Short label of the connection of that version; null = the default. */
  model: string | null
  budget: number
}

export interface AgentDetail extends AgentSummary {
  criteria: string
  originalCriteria: string
  versions: AgentVersion[]
  /** Latest calls and corrections, newest first. */
  recent: AgentActivity[]
}

export interface AgentVersionDetail {
  version: number
  by: string
  at: string
  note: string
  original: boolean
  criteria: string
  budget: number
  model: { connection: string; connectionName: string; model: string } | null
}

// Uptime Kuma 2.x import (POST /import/uptime-kuma[/preview]). `name` comes from the uploaded file: render it as text.
export interface KumaNote {
  code: string
  value?: string
}

export interface KumaItem {
  kumaId: number
  name: string
  kind: string
  as?: string
  target?: string
  action: 'create' | 'skip'
  reason?: string
  notes: KumaNote[]
  id?: number | string
}

export interface KumaReport {
  applied: boolean
  monitors: KumaItem[]
  notifications: KumaItem[]
  maintenance: KumaItem[]
}
