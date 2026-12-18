-- Backups and system updates each agent reports (message "jobs" and
-- "packages"). jobs keeps one row per scheduled task with a stable numeric id
-- for the API; job_runs every execution seen, kept a year, so the history
-- outlives the machine's own journal and task logs. A job not reported for
-- 30 days is forgotten with its runs and monitor (fleet.pruneJobs).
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

-- Last report of each PBS datastore.
CREATE TABLE backup_stores (
  machine_id INTEGER NOT NULL,
  name       TEXT NOT NULL,
  data       TEXT NOT NULL, -- agentproto.BackupStore
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (machine_id, name)
);

-- Last package report of each machine (pending, kernel, reboot).
CREATE TABLE packages (
  machine_id INTEGER PRIMARY KEY,
  data       TEXT NOT NULL, -- agentproto.PackagesReport without history
  updated_at INTEGER NOT NULL
);

-- apt history.log entries, kept a year.
CREATE TABLE apt_runs (
  machine_id INTEGER NOT NULL,
  start      INTEGER NOT NULL,
  data       TEXT NOT NULL, -- agentproto.AptRun
  PRIMARY KEY (machine_id, start)
);
