-- What the update reviewer (fleet.reviewLoop) said about each update job:
-- before its next run («antes», run_id «next:<unix ms>») and after each run
-- («despues»). By «ia» or, without AI, «reglas». Kept a year with the runs.
CREATE TABLE job_reviews (
  job     INTEGER NOT NULL, -- jobs.id
  run_id  TEXT NOT NULL,
  phase   TEXT NOT NULL,    -- antes | despues
  verdict TEXT NOT NULL,    -- ok | revisar | problema
  text    TEXT NOT NULL,
  by      TEXT NOT NULL,    -- ia | reglas
  at      INTEGER NOT NULL,
  PRIMARY KEY (job, run_id, phase)
);
