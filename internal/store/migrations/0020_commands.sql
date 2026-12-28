-- Commands a person approved. approval is what they said yes to, "chat:<id>":
-- being unique, it runs one command and no more.
CREATE TABLE commands (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  ref         TEXT NOT NULL UNIQUE,
  approval    TEXT NOT NULL UNIQUE,
  machine_id  INTEGER NOT NULL,
  machine     TEXT NOT NULL,
  command     TEXT NOT NULL,
  sha256      TEXT NOT NULL,
  why         TEXT NOT NULL DEFAULT '',
  asked_by    TEXT NOT NULL,
  approved_by TEXT NOT NULL,
  state       TEXT NOT NULL DEFAULT 'running' CHECK (state IN ('running','done','timeout','stopped','failed','unknown')),
  exit_code   INTEGER,
  output      TEXT NOT NULL DEFAULT '',
  started_at  INTEGER NOT NULL,
  ended_at    INTEGER
);
CREATE UNIQUE INDEX commands_running ON commands(machine_id) WHERE state='running';
