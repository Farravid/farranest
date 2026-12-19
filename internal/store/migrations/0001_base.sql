-- Farranest base schema (0.1.0).
-- Accounts and access
CREATE TABLE users (
  id INTEGER PRIMARY KEY,
  username TEXT NOT NULL UNIQUE COLLATE NOCASE,
  password_hash TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL CHECK (role IN ('admin','viewer')),
  totp_secret TEXT NOT NULL DEFAULT '',
  totp_enabled INTEGER NOT NULL DEFAULT 0,
  language TEXT NOT NULL DEFAULT 'en',
  theme TEXT NOT NULL DEFAULT 'system',
  oidc_subject TEXT UNIQUE,
  created_at INTEGER NOT NULL,
  scopes TEXT NOT NULL DEFAULT '[]',
  totp_pending TEXT NOT NULL DEFAULT '',
  totp_last_step INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE sessions (
  id INTEGER PRIMARY KEY,
  token_hash BLOB NOT NULL UNIQUE,
  user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  csrf TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  ip TEXT NOT NULL DEFAULT '',
  user_agent TEXT NOT NULL DEFAULT ''
);
CREATE TABLE kv (key TEXT PRIMARY KEY, value TEXT NOT NULL);

-- Monitoring and incidents
CREATE TABLE monitors (
  id INTEGER PRIMARY KEY,
  config TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT '{}',
  push_token TEXT UNIQUE,
  created_at INTEGER NOT NULL,
  deleted_at INTEGER
);

-- Service catalog
CREATE TABLE services (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  url TEXT NOT NULL DEFAULT '',
  grp TEXT NOT NULL DEFAULT '',
  icon TEXT NOT NULL DEFAULT '',
  description TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT 'manual',
  source_ref TEXT NOT NULL DEFAULT '',
  monitor_id INTEGER REFERENCES monitors(id) ON DELETE SET NULL,
  ord INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  archived_at INTEGER,
  archived_monitors TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE discovered (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  url TEXT NOT NULL DEFAULT '',
  grp TEXT NOT NULL DEFAULT '',
  icon TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL,
  source_ref TEXT NOT NULL,
  image TEXT NOT NULL DEFAULT '',
  ports TEXT NOT NULL DEFAULT '[]',
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','accepted','dismissed')),
  check_url TEXT NOT NULL DEFAULT '',
  protected INTEGER NOT NULL DEFAULT 0,
  unit TEXT NOT NULL DEFAULT '',
  container TEXT NOT NULL DEFAULT '',
  no_check TEXT NOT NULL DEFAULT '',
  UNIQUE (source, source_ref)
);
CREATE TABLE heartbeats (
  monitor_id INTEGER NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
  t INTEGER NOT NULL,
  status TEXT NOT NULL,
  latency REAL,
  message TEXT NOT NULL DEFAULT ''
);
CREATE INDEX heartbeats_monitor_t ON heartbeats(monitor_id, t);
CREATE TABLE rollups (
  monitor_id INTEGER NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
  res INTEGER NOT NULL,
  t INTEGER NOT NULL,
  n INTEGER NOT NULL,
  lat_min REAL, lat_avg REAL, lat_max REAL,
  up_n INTEGER NOT NULL, degraded_n INTEGER NOT NULL, down_n INTEGER NOT NULL, other_n INTEGER NOT NULL,
  PRIMARY KEY (monitor_id, res, t)
) WITHOUT ROWID;
CREATE TABLE incidents (
  id INTEGER PRIMARY KEY,
  monitor_id INTEGER NOT NULL REFERENCES monitors(id) ON DELETE CASCADE,
  status TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  cause TEXT NOT NULL,
  message TEXT NOT NULL DEFAULT '',
  notified INTEGER NOT NULL DEFAULT 0,
  suppressed_by INTEGER,
  kind TEXT NOT NULL DEFAULT 'down',
  end_reason TEXT NOT NULL DEFAULT ''
);
CREATE INDEX incidents_monitor ON incidents(monitor_id, started_at);
CREATE TABLE maintenance (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  monitor_ids TEXT NOT NULL DEFAULT '[]',
  starts_at INTEGER NOT NULL,
  ends_at INTEGER NOT NULL,
  recurrence TEXT NOT NULL DEFAULT 'none',
  reason TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);

-- Audit, API keys and approvals
CREATE TABLE audit (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  actor TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  undo TEXT,
  undone_at INTEGER,
  undone_by TEXT,
  actor_kind TEXT NOT NULL DEFAULT 'user'
);
CREATE INDEX audit_at ON audit(at);
CREATE TABLE api_keys (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  prefix TEXT NOT NULL UNIQUE,
  secret_hash BLOB NOT NULL,
  scopes TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL DEFAULT '',
  last_used_at INTEGER,
  expires_at INTEGER
);

-- Machines and agents
CREATE TABLE machines (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  hostname TEXT NOT NULL DEFAULT '',
  os TEXT NOT NULL DEFAULT 'linux',
  os_version TEXT NOT NULL DEFAULT '',
  chassis TEXT NOT NULL DEFAULT 'unknown',
  arch TEXT NOT NULL DEFAULT '',
  agent_version TEXT NOT NULL DEFAULT '',
  power TEXT NOT NULL DEFAULT 'always' CHECK (power IN ('always','intermittent')),
  power_set INTEGER NOT NULL DEFAULT 0,        -- a person chose power; templates no longer change it
  local INTEGER NOT NULL DEFAULT 0,
  fingerprint TEXT NOT NULL DEFAULT '',
  pubkey BLOB,
  approval TEXT NOT NULL DEFAULT 'approved' CHECK (approval IN ('approved','pending','rejected')),
  status TEXT NOT NULL DEFAULT 'off',
  status_since INTEGER NOT NULL,
  last_seen INTEGER,
  bye_at INTEGER,
  monitor_id INTEGER,
  latest TEXT,                                  -- last metrics, to show something after a restart
  containers TEXT NOT NULL DEFAULT '[]',        -- last container snapshot (remote agents)
  units TEXT NOT NULL DEFAULT '[]',             -- last systemd snapshot
  created_at INTEGER NOT NULL,
  addrs TEXT NOT NULL DEFAULT '[]',
  gateway TEXT NOT NULL DEFAULT '',
  name_set INTEGER NOT NULL DEFAULT 0          -- a person named it; the agent's hostname no longer renames it
);
CREATE UNIQUE INDEX machines_fp ON machines(fingerprint) WHERE fingerprint <> '';
CREATE TABLE enroll_tokens (
  hash BLOB PRIMARY KEY,
  created_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  used_at INTEGER,
  machine_id INTEGER
);
CREATE TABLE machine_metrics (
  machine_id INTEGER NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
  t INTEGER NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (machine_id, t)
) WITHOUT ROWID;
CREATE TABLE machine_rollups (
  machine_id INTEGER NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
  res INTEGER NOT NULL,
  t INTEGER NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (machine_id, res, t)
) WITHOUT ROWID;

-- Review queue
CREATE TABLE review_items (
  id INTEGER PRIMARY KEY,
  kind TEXT NOT NULL CHECK (kind IN ('added','approval')),
  resource TEXT NOT NULL,
  resource_id TEXT NOT NULL,
  title TEXT NOT NULL,
  summary TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open','acked','undone','approved','rejected')),
  undo TEXT,
  decided_at INTEGER,
  decided_by TEXT
);
CREATE INDEX review_open ON review_items(state, created_at);
CREATE TABLE ignored (
  resource TEXT NOT NULL,
  ref TEXT NOT NULL,
  at INTEGER NOT NULL,
  PRIMARY KEY (resource, ref)
) WITHOUT ROWID;
CREATE TABLE idempotency (
  key TEXT PRIMARY KEY,
  actor TEXT NOT NULL,
  route TEXT NOT NULL,
  status INTEGER NOT NULL,
  body TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE TABLE approvals (
  id INTEGER PRIMARY KEY,
  key_id INTEGER NOT NULL,
  key_name TEXT NOT NULL,
  method TEXT NOT NULL,
  path TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  headers TEXT NOT NULL DEFAULT '{}',
  summary TEXT NOT NULL,
  requested_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected','expired','failed')),
  decided_by TEXT,
  decided_at INTEGER,
  result_status INTEGER,
  result_body TEXT,
  review_id INTEGER,
  -- SHA-256 of the one-time tokens behind the ntfy buttons; cleared once decided.
  approve_token BLOB,
  reject_token BLOB,
  detail TEXT NOT NULL DEFAULT ''
);
CREATE INDEX approvals_status ON approvals(status, requested_at);
CREATE TABLE incident_remediations (
  id INTEGER PRIMARY KEY,
  incident_id INTEGER NOT NULL,
  actor TEXT NOT NULL,
  action TEXT NOT NULL,
  run_id INTEGER,
  at INTEGER NOT NULL,
  check_at INTEGER NOT NULL,
  outcome TEXT NOT NULL DEFAULT 'pending' CHECK (outcome IN ('pending','resolved','unresolved'))
);
CREATE INDEX incident_remediations_incident ON incident_remediations(incident_id);
CREATE TABLE incident_escalations (
  incident_id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  reason TEXT NOT NULL
);

-- Runbooks
CREATE TABLE runbook_runs (
  id INTEGER PRIMARY KEY,
  runbook_id TEXT NOT NULL,
  runbook_name TEXT NOT NULL,
  actor TEXT NOT NULL,
  actor_kind TEXT NOT NULL,
  dry_run INTEGER NOT NULL DEFAULT 0,
  incident_id INTEGER,
  status TEXT NOT NULL CHECK (status IN ('running','succeeded','failed')),
  started_at INTEGER NOT NULL,
  ended_at INTEGER,
  steps TEXT NOT NULL DEFAULT '[]',
  idem_key TEXT
);
CREATE INDEX runbook_runs_by_runbook ON runbook_runs(runbook_id, started_at);
CREATE UNIQUE INDEX runbook_runs_idem ON runbook_runs(actor, idem_key) WHERE idem_key IS NOT NULL;

-- LAN devices
CREATE TABLE devices (
  mac TEXT PRIMARY KEY,                 -- aa:bb:cc:dd:ee:ff
  ip TEXT NOT NULL DEFAULT '',
  vendor TEXT NOT NULL DEFAULT '',
  random INTEGER NOT NULL DEFAULT 0,
  mdns TEXT NOT NULL DEFAULT '',
  netbios TEXT NOT NULL DEFAULT '',
  dns TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',         -- set by a person, wins over deduced names
  notes TEXT NOT NULL DEFAULT '',
  grp TEXT NOT NULL DEFAULT '',
  known INTEGER NOT NULL DEFAULT 0,
  muted INTEGER NOT NULL DEFAULT 0,
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  last_scan INTEGER NOT NULL DEFAULT 0,  -- sequence number of the last scan that saw it
  rtt_ms REAL,
  via TEXT NOT NULL DEFAULT '[]',
  alerted_at INTEGER                    -- the one unknown-device alert was sent
);
CREATE TABLE device_ips (
  mac TEXT NOT NULL REFERENCES devices(mac) ON DELETE CASCADE,
  ip TEXT NOT NULL,
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  PRIMARY KEY (mac, ip)
) WITHOUT ROWID;

-- Container updates
CREATE TABLE update_policies (
  container_id TEXT PRIMARY KEY,       -- "<machineId>:<name>"
  strategy TEXT,                       -- JSON upd.Strategy set by a person; NULL = inferred
  verify_seconds INTEGER NOT NULL DEFAULT 0, -- 0 = settings default
  skip_tag TEXT NOT NULL DEFAULT '',
  review_id INTEGER,                   -- open «Apply?» review item, if any
  review_tag TEXT NOT NULL DEFAULT ''
);
CREATE TABLE update_items (
  container_id TEXT PRIMARY KEY,
  data TEXT NOT NULL,
  checked_at INTEGER NOT NULL
);
CREATE TABLE update_runs (
  id INTEGER PRIMARY KEY,
  container_id TEXT NOT NULL,
  state TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  data TEXT NOT NULL
);
CREATE INDEX update_runs_container ON update_runs(container_id, started_at DESC);
CREATE TABLE update_assessments (
  image TEXT NOT NULL,
  tag TEXT NOT NULL,
  data TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (image, tag)
) WITHOUT ROWID;

-- Chat
CREATE TABLE chat_conversations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX chat_conversations_user ON chat_conversations(user_id, updated_at);
CREATE TABLE chat_messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
  role TEXT NOT NULL,                 -- user | assistant | tool (tool results are internal)
  text TEXT NOT NULL DEFAULT '',
  calls TEXT NOT NULL DEFAULT '[]',   -- assistant: the tool calls as the API shows them
  call_id TEXT NOT NULL DEFAULT '',   -- tool: the call it answers
  tool_name TEXT NOT NULL DEFAULT '',
  error TEXT,
  created_at INTEGER NOT NULL
);
CREATE INDEX chat_messages_conv ON chat_messages(conversation_id, id);
CREATE TABLE chat_actions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
  message_id INTEGER NOT NULL,
  call_id TEXT NOT NULL,
  tool TEXT NOT NULL,
  args TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending', -- pending | confirmed | rejected | expired | approval | failed
  created_at INTEGER NOT NULL,
  decided_at INTEGER
);
CREATE INDEX chat_actions_conv ON chat_actions(conversation_id, state);
CREATE TABLE update_fixes (
  id INTEGER PRIMARY KEY,
  run_id INTEGER NOT NULL,     -- the failed update it fixes
  pr_run_id INTEGER,           -- the update run that opened its PR
  container_id TEXT NOT NULL,
  state TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  data TEXT NOT NULL
);
CREATE INDEX update_fixes_run ON update_fixes(run_id, id DESC);
CREATE INDEX update_fixes_pr_run ON update_fixes(pr_run_id);

-- Homelab map
CREATE TABLE homelab_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  version INTEGER NOT NULL,
  graph TEXT NOT NULL,          -- facts-only graph JSON
  built_at INTEGER NOT NULL
);
CREATE TABLE homelab_changes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at INTEGER NOT NULL,
  kind TEXT NOT NULL,           -- node_added | node_removed | status_changed | label_changed | edge_added | edge_removed
  node_id TEXT,
  edge_id TEXT,
  label TEXT NOT NULL DEFAULT '',
  from_v TEXT,
  to_v TEXT,
  summary TEXT NOT NULL DEFAULT '',
  payload TEXT                  -- the node or edge as it was
);
CREATE INDEX homelab_changes_at ON homelab_changes(at);
CREATE INDEX homelab_changes_node ON homelab_changes(node_id, at);
CREATE TABLE homelab_parents (
  child INTEGER NOT NULL,
  parent INTEGER NOT NULL,
  state TEXT NOT NULL,          -- added | undone
  at INTEGER NOT NULL,
  PRIMARY KEY (child, parent)
);

-- Pilot
CREATE TABLE pilot_actions (
  id          INTEGER PRIMARY KEY,
  action      TEXT NOT NULL,
  target      TEXT NOT NULL,
  title       TEXT NOT NULL,
  reason      TEXT NOT NULL DEFAULT '',
  source      TEXT NOT NULL DEFAULT 'rule',
  mode        TEXT NOT NULL,             -- auto | ask
  state       TEXT NOT NULL,             -- applying | verifying | done | failed | undone | awaiting | rejected | skipped
  note        TEXT,
  params      TEXT,                      -- JSON, to apply it later (ask) or again
  undo        TEXT,                      -- JSON, how to reverse it
  created_at  INTEGER NOT NULL,
  applied_at  INTEGER,
  verify_at   INTEGER,                   -- when the pending verification is due
  verified_at INTEGER,
  result      TEXT,
  review_id   INTEGER,
  link        TEXT,
  audit_id    INTEGER,                   -- the pilot's undoable audit entry
  -- SHA-256 of the one-time tokens behind the ntfy buttons; cleared once decided.
  approve_token BLOB,
  reject_token BLOB
);
CREATE INDEX pilot_actions_target ON pilot_actions(action, target, id);
CREATE INDEX pilot_actions_state ON pilot_actions(state, verify_at);
CREATE INDEX pilot_actions_applied ON pilot_actions(applied_at);
CREATE TABLE pilot_state (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

-- Egress
CREATE TABLE egress_flows (
  machine_id INTEGER NOT NULL,
  owner_kind TEXT NOT NULL, -- container | unit | process
  owner      TEXT NOT NULL, -- container name, unit name or process name
  proto      TEXT NOT NULL, -- tcp | udp
  remote     TEXT NOT NULL, -- ip:port
  first_at   INTEGER NOT NULL,
  last_at    INTEGER NOT NULL,
  seen       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (machine_id, owner_kind, owner, proto, remote)
);
CREATE INDEX egress_flows_last ON egress_flows(last_at);
CREATE TABLE egress_watch (
  machine_id INTEGER PRIMARY KEY,
  since      INTEGER NOT NULL,
  last_at    INTEGER NOT NULL
);

-- Per-machine reports: SMART, jobs, backups, packages
CREATE TABLE smart_disks (
  machine_id INTEGER NOT NULL,
  disk_id    TEXT NOT NULL,
  data       TEXT NOT NULL, -- agentproto.SmartDisk
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (machine_id, disk_id)
);
CREATE TABLE smart_history (
  machine_id INTEGER NOT NULL,
  disk_id    TEXT NOT NULL,
  t          INTEGER NOT NULL,
  temp       REAL,
  counters   TEXT NOT NULL, -- JSON {"reallocated": 0, "crc": 3, …}
  PRIMARY KEY (machine_id, disk_id, t)
);
CREATE INDEX smart_history_t ON smart_history(t);
CREATE TABLE jobs (
  id         INTEGER PRIMARY KEY,
  machine_id INTEGER NOT NULL,
  job_id     TEXT NOT NULL,
  data       TEXT NOT NULL, -- agentproto.Job without runs
  seen_at    INTEGER NOT NULL,
  UNIQUE (machine_id, job_id)
);
CREATE TABLE job_runs (
  job    INTEGER NOT NULL, -- jobs.id
  run_id TEXT NOT NULL,
  start  INTEGER NOT NULL,
  data   TEXT NOT NULL, -- agentproto.JobRun
  PRIMARY KEY (job, run_id)
);
CREATE INDEX job_runs_start ON job_runs(job, start);
CREATE TABLE backup_stores (
  machine_id INTEGER NOT NULL,
  name       TEXT NOT NULL,
  data       TEXT NOT NULL, -- agentproto.BackupStore
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (machine_id, name)
);
CREATE TABLE packages (
  machine_id INTEGER PRIMARY KEY,
  data       TEXT NOT NULL, -- agentproto.PackagesReport without history
  updated_at INTEGER NOT NULL
);
CREATE TABLE apt_runs (
  machine_id INTEGER NOT NULL,
  start      INTEGER NOT NULL,
  data       TEXT NOT NULL, -- agentproto.AptRun
  PRIMARY KEY (machine_id, start)
);

-- Agent tasks
CREATE TABLE tasks (
  id              INTEGER PRIMARY KEY,
  machine_id      INTEGER NOT NULL,
  name            TEXT NOT NULL,
  def             TEXT NOT NULL, -- agentproto.TaskDef
  version         INTEGER NOT NULL,
  applied_version INTEGER NOT NULL DEFAULT 0, -- last version the agent accepted
  apply_error     TEXT NOT NULL DEFAULT '',
  updated_by      TEXT NOT NULL,
  updated_at      INTEGER NOT NULL,
  UNIQUE (machine_id, name)
);
CREATE TABLE task_versions (
  task    INTEGER NOT NULL,
  version INTEGER NOT NULL,
  def     TEXT NOT NULL,
  by      TEXT NOT NULL,
  at      INTEGER NOT NULL,
  PRIMARY KEY (task, version)
);
CREATE TABLE job_reviews (
  job     INTEGER NOT NULL, -- jobs.id
  run_id  TEXT NOT NULL,
  phase   TEXT NOT NULL,    -- antes | despues
  verdict TEXT NOT NULL,    -- ok | revisar | problema
  text    TEXT NOT NULL,
  by      TEXT NOT NULL,    -- ai | rules
  at      INTEGER NOT NULL,
  PRIMARY KEY (job, run_id, phase)
);
CREATE TABLE backup_repos (
  id            INTEGER PRIMARY KEY,
  machine_id    INTEGER NOT NULL,
  name          TEXT NOT NULL,
  url           TEXT NOT NULL,
  password_file TEXT NOT NULL,
  options       TEXT NOT NULL DEFAULT '[]', -- JSON, restic -o
  lock          TEXT NOT NULL DEFAULT '',
  created_by    TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  UNIQUE (machine_id, url)
);
CREATE TABLE repo_cache (
  repo INTEGER NOT NULL,
  what TEXT NOT NULL,
  data TEXT NOT NULL,
  at   INTEGER NOT NULL,
  PRIMARY KEY (repo, what)
);
CREATE TABLE update_reviews (
  container_id TEXT NOT NULL,
  tag          TEXT NOT NULL,
  verdict      TEXT NOT NULL, -- proceed | wait
  text         TEXT NOT NULL,
  checks       TEXT NOT NULL DEFAULT '[]', -- JSON array of strings
  by           TEXT NOT NULL, -- ai | rules
  at           INTEGER NOT NULL,
  PRIMARY KEY (container_id, tag)
);

-- AI agents
CREATE TABLE agent_versions (
  agent    TEXT NOT NULL,             -- perfiles.Profile.ID
  version  INTEGER NOT NULL,
  criteria TEXT NOT NULL DEFAULT '',  -- '' = the original from the binary
  model    TEXT NOT NULL DEFAULT '',  -- JSON perfiles.Model (key sealed); '' = Settings › AI
  by       TEXT NOT NULL,
  at       INTEGER NOT NULL,
  note     TEXT NOT NULL DEFAULT '',
  autonomy TEXT NOT NULL DEFAULT 'ask',
  budget   INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (agent, version)
);
CREATE TABLE agent_activity (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  agent       TEXT NOT NULL,
  mode        TEXT NOT NULL,
  at          INTEGER NOT NULL,
  subject     TEXT NOT NULL DEFAULT '',  -- for a person: «immich 2.3 → 2.4»
  link        TEXT NOT NULL DEFAULT '',  -- route of the web ('' = none)
  ref         TEXT NOT NULL DEFAULT '',  -- the object, so a correction finds the call
  model       TEXT NOT NULL DEFAULT '',  -- 'rules': Farranest's rules decided without the AI
  duration_ms INTEGER NOT NULL DEFAULT 0,
  verdict     TEXT NOT NULL DEFAULT '',
  error       TEXT NOT NULL DEFAULT '',
  tools       TEXT NOT NULL DEFAULT '',  -- JSON [{tool, note}] in order; note '' = it went well
  action      TEXT NOT NULL DEFAULT '',  -- Farranest's words for the action asked for and what became of it
  action_id   INTEGER,                   -- pilot_actions.id (NULL: none, or refused)
  tokens      INTEGER NOT NULL DEFAULT 0,
  paid        INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX agent_activity_agent_at ON agent_activity(agent, at);
CREATE INDEX agent_activity_ref ON agent_activity(agent, mode, ref);
CREATE TABLE agent_corrections (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  activity_id INTEGER,                   -- the call it corrects (NULL: not found)
  agent       TEXT NOT NULL,
  mode        TEXT NOT NULL,
  at          INTEGER NOT NULL,
  by          TEXT NOT NULL,
  kind        TEXT NOT NULL,             -- applied_while_waiting | fix_discarded | action_rejected | action_undone
  summary     TEXT NOT NULL,
  link        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX agent_corrections_agent_at ON agent_corrections(agent, at);
CREATE INDEX agent_corrections_activity ON agent_corrections(activity_id);
CREATE INDEX agent_activity_action ON agent_activity(action_id);
CREATE TABLE incident_diagnoses (
  incident_id INTEGER NOT NULL REFERENCES incidents(id) ON DELETE CASCADE,
  kind        TEXT NOT NULL,              -- diagnosis | follow_up
  state       TEXT NOT NULL,              -- pending | done | failed
  at          INTEGER NOT NULL,
  summary     TEXT NOT NULL DEFAULT '',   -- one line
  body        TEXT NOT NULL DEFAULT '',   -- JSON: cause, confidence, evidence, recommendation
  action      TEXT NOT NULL DEFAULT '',   -- Farranest's words for the action asked for
  action_id   INTEGER,                    -- pilot_actions.id
  model       TEXT NOT NULL DEFAULT '',
  error       TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (incident_id, kind)
);
CREATE INDEX incident_diagnoses_at ON incident_diagnoses(at);
CREATE TABLE agent_calls (
  activity_id INTEGER PRIMARY KEY REFERENCES agent_activity(id) ON DELETE CASCADE,
  at          INTEGER NOT NULL,
  input       TEXT NOT NULL,
  steps       TEXT NOT NULL DEFAULT '',  -- JSON [{tool, args, result}] in order
  output      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX agent_calls_at ON agent_calls(at);
