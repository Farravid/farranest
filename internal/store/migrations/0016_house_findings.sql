-- What the house review found. A finding is what it is (kind), where (resource)
-- and, in a log, which error (pattern), whatever its text says: while it is open there is one row, told
-- once. One that ended and comes back is another row.
CREATE TABLE house_findings (
  id             INTEGER PRIMARY KEY,
  kind           TEXT NOT NULL,
  resource       TEXT NOT NULL,
  pattern        TEXT NOT NULL DEFAULT '', -- the line of a log without what varies in it
  machine_id     INTEGER NOT NULL DEFAULT 0,
  name           TEXT NOT NULL,
  link           TEXT NOT NULL DEFAULT '',
  level          INTEGER NOT NULL,
  title          TEXT NOT NULL,
  detail         TEXT NOT NULL,
  proof          TEXT NOT NULL DEFAULT '', -- the line of a log it was read in
  probe          TEXT NOT NULL DEFAULT '', -- the part of that line that is looked for again
  base           INTEGER NOT NULL DEFAULT 0, -- the figure it is compared with while it lasts
  verdict        TEXT NOT NULL DEFAULT '', -- '' not judged yet | tell | aside
  why            TEXT NOT NULL DEFAULT '', -- the agent's words
  todo           TEXT NOT NULL DEFAULT '',
  action         TEXT NOT NULL DEFAULT '', -- what it asked the pilot for, and what became of it
  action_id      INTEGER,
  first_seen     INTEGER NOT NULL,
  last_seen      INTEGER NOT NULL,
  notified_at    INTEGER,
  notified_level INTEGER NOT NULL DEFAULT 0,
  known_at       INTEGER, -- a person said "I know"
  known_by       TEXT NOT NULL DEFAULT '',
  ended_at       INTEGER
);
CREATE UNIQUE INDEX house_findings_open ON house_findings(kind, resource, pattern) WHERE ended_at IS NULL;
