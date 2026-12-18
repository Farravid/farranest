-- Phase 3: runbook executions (ARCHITECTURE.md, «Runbooks»). Step results are
-- kept as JSON: the list is short and always read whole.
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
