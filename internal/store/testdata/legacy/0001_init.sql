CREATE TABLE users (
  id INTEGER PRIMARY KEY,
  username TEXT NOT NULL UNIQUE COLLATE NOCASE,
  password_hash TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL CHECK (role IN ('admin','viewer')),
  totp_secret TEXT NOT NULL DEFAULT '',
  totp_enabled INTEGER NOT NULL DEFAULT 0,
  language TEXT NOT NULL DEFAULT 'es',
  theme TEXT NOT NULL DEFAULT 'system',
  oidc_subject TEXT UNIQUE,
  created_at INTEGER NOT NULL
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

CREATE TABLE monitors (
  id INTEGER PRIMARY KEY,
  config TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT '{}',
  push_token TEXT UNIQUE,
  created_at INTEGER NOT NULL,
  deleted_at INTEGER
);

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
  created_at INTEGER NOT NULL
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

-- res is the bucket width in seconds (900 or 3600); counts are heartbeats per status.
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
  suppressed_by INTEGER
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

CREATE TABLE audit (
  id INTEGER PRIMARY KEY,
  at INTEGER NOT NULL,
  actor TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  undo TEXT,
  undone_at INTEGER,
  undone_by TEXT
);
CREATE INDEX audit_at ON audit(at);
