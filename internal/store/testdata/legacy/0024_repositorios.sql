-- restic repositories Farranest reads through an agent (fleet/repos.go). Only how
-- to open them: the password stays in password_file, on the machine.
CREATE TABLE backup_repos (
  id            INTEGER PRIMARY KEY,
  machine_id    INTEGER NOT NULL,
  name          TEXT NOT NULL,
  url           TEXT NOT NULL,
  password_file TEXT NOT NULL,
  options       TEXT NOT NULL DEFAULT '[]', -- JSON, restic -o
  lock          TEXT NOT NULL DEFAULT '',
  created_by    TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  UNIQUE (machine_id, url)
);

-- What Farranest last read of each repository and its long operations:
-- what = snapshots | stats | check | restore:<id>. data is JSON with the
-- result, or {state, error} while running or after failing.
CREATE TABLE repo_cache (
  repo INTEGER NOT NULL,
  what TEXT NOT NULL,
  data TEXT NOT NULL,
  at   INTEGER NOT NULL,
  PRIMARY KEY (repo, what)
);
