-- Phase 8: the autopilot's journal. One row per action it took or proposed.
CREATE TABLE pilot_actions (
  id          INTEGER PRIMARY KEY,
  action      TEXT NOT NULL,
  target      TEXT NOT NULL,
  title       TEXT NOT NULL,
  reason      TEXT NOT NULL DEFAULT '',
  source      TEXT NOT NULL DEFAULT 'rule',
  mode        TEXT NOT NULL,             -- auto | ask
  state       TEXT NOT NULL,             -- applying | verifying | done | failed | undone | awaiting | rejected | skipped
  note        TEXT,
  params      TEXT,                      -- JSON, to apply it later (ask) or again
  undo        TEXT,                      -- JSON, how to reverse it
  created_at  INTEGER NOT NULL,
  applied_at  INTEGER,
  verify_at   INTEGER,                   -- when the pending verification is due
  verified_at INTEGER,
  result      TEXT,
  review_id   INTEGER,
  link        TEXT,
  audit_id    INTEGER                    -- the pilot's undoable audit entry
);
CREATE INDEX pilot_actions_target ON pilot_actions(action, target, id);
CREATE INDEX pilot_actions_state ON pilot_actions(state, verify_at);
CREATE INDEX pilot_actions_applied ON pilot_actions(applied_at);

-- Small state that isn't configuration: when each digest was last sent, when
-- the hourly limit was last announced.
CREATE TABLE pilot_state (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
