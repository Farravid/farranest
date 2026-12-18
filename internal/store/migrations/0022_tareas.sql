-- Farranest's own tasks (a bash script run as root by systemd on a schedule) on
-- each machine. tasks holds the definition Farranest wants; the agent applies it
-- (tasks.apply). task_versions keeps every saved definition so a change can
-- be undone; they go with their task.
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

-- What a person needs to see to approve a key's request (a task's script, as
-- a diff); empty for the rest.
ALTER TABLE approvals ADD COLUMN detail TEXT NOT NULL DEFAULT '';
