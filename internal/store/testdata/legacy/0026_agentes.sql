-- Changes a person made to an AI agent's profile (internal/perfiles). Each
-- save is a new version with the whole state; no rows means the original
-- from the binary. Restoring an old one, or going back to the original,
-- saves another version.
CREATE TABLE agent_versions (
  agent    TEXT NOT NULL,             -- perfiles.Profile.ID
  version  INTEGER NOT NULL,
  criterio TEXT NOT NULL DEFAULT '',  -- '' = the original from the binary
  model    TEXT NOT NULL DEFAULT '',  -- JSON perfiles.Model (key sealed); '' = Settings › AI
  by       TEXT NOT NULL,
  at       INTEGER NOT NULL,
  note     TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (agent, version)
);
