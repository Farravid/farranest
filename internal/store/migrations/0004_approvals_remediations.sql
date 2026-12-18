-- Phase 3: destructive requests by API keys wait for a person (ARCHITECTURE.md,
-- «Acciones destructive pedidas por una clave»), and fix attempts by agents
-- are tracked per incident («Bucle de autoarreglo»).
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
  reject_token BLOB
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
