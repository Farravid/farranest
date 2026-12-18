-- Phase 6: fix proposals of the update assistant (ARCHITECTURE.md,
-- «Asistente de actualizaciones»). data is the JSON proposal; it never holds
-- a secret value (the AI only sees masked files).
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
