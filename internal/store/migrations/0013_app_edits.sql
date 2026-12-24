-- Changes of an app's files made by Farranest (internal/appedit).
CREATE TABLE app_edits (
  id        TEXT PRIMARY KEY,           -- also names the copy its agent keeps
  container TEXT NOT NULL,              -- '<machine>:<name>'
  machine   INTEGER NOT NULL,
  path      TEXT NOT NULL,
  status    TEXT NOT NULL,              -- writing, restarting, checking, done, reverting, reverted, revert_failed, failed, pr
  message   TEXT NOT NULL DEFAULT '',
  actor     TEXT NOT NULL,
  data      TEXT NOT NULL,              -- JSON (appedit.data): the diff, with its secrets hidden, and what undoing needs
  at        INTEGER NOT NULL,           -- ms
  finished  INTEGER,
  audit_id  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX app_edits_container ON app_edits(container, at);
