-- Phase 5: container updates (ARCHITECTURE.md, «Fase 5: Actualizaciones»).

-- A person's choices per container: strategy override, hook, verification,
-- skipped tag. Absent row = everything inferred.
CREATE TABLE update_policies (
  container_id TEXT PRIMARY KEY,       -- "<machineId>:<name>"
  strategy TEXT,                       -- JSON upd.Strategy set by a person; NULL = inferred
  pre_runbook TEXT NOT NULL DEFAULT '',
  verify_seconds INTEGER NOT NULL DEFAULT 0, -- 0 = settings default
  skip_tag TEXT NOT NULL DEFAULT '',
  review_id INTEGER,                   -- open «¿Aplicar?» review item, if any
  review_tag TEXT NOT NULL DEFAULT ''
);

-- The last check of each container (JSON UpdateItem without live fields).
CREATE TABLE update_items (
  container_id TEXT PRIMARY KEY,
  data TEXT NOT NULL,
  checked_at INTEGER NOT NULL
);

-- Each update or revert, with its steps (JSON UpdateRun).
CREATE TABLE update_runs (
  id INTEGER PRIMARY KEY,
  container_id TEXT NOT NULL,
  state TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  data TEXT NOT NULL
);
CREATE INDEX update_runs_container ON update_runs(container_id, started_at DESC);

-- Risk assessments by image and tag: release notes don't change.
CREATE TABLE update_assessments (
  image TEXT NOT NULL,
  tag TEXT NOT NULL,
  data TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY (image, tag)
) WITHOUT ROWID;
