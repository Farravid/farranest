-- Phase 2: machines, their metrics, containers and units (ARCHITECTURE.md, «Machines and farranest-agent»).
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
  created_at INTEGER NOT NULL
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

-- One row per machine and minute: the minute's averages as {"cpu":12.5,"disk:/srv":91,…}.
CREATE TABLE machine_metrics (
  machine_id INTEGER NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
  t INTEGER NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (machine_id, t)
) WITHOUT ROWID;

-- res is the bucket width in seconds (900 or 3600).
CREATE TABLE machine_rollups (
  machine_id INTEGER NOT NULL REFERENCES machines(id) ON DELETE CASCADE,
  res INTEGER NOT NULL,
  t INTEGER NOT NULL,
  data TEXT NOT NULL,
  PRIMARY KEY (machine_id, res, t)
) WITHOUT ROWID;

-- What Farranest added or needs approved (principle «Farranest configures itself»).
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

-- Decisions to remember: what a person removed must not come back on its own.
CREATE TABLE ignored (
  resource TEXT NOT NULL,
  ref TEXT NOT NULL,
  at INTEGER NOT NULL,
  PRIMARY KEY (resource, ref)
) WITHOUT ROWID;

-- Idempotency-Key → stored answer, for 24 h.
CREATE TABLE idempotency (
  key TEXT PRIMARY KEY,
  actor TEXT NOT NULL,
  route TEXT NOT NULL,
  status INTEGER NOT NULL,
  body TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
