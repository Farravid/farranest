-- When each AI agent works and how much its model reasons. Apart from
-- agent_versions: neither makes a new version of the agent.
CREATE TABLE agent_settings (
  agent     TEXT PRIMARY KEY,           -- perfiles.Profile.ID
  daily_at  TEXT NOT NULL,              -- 'HH:MM'; '' = right away
  daily_set INTEGER NOT NULL DEFAULT 0, -- when a person chose daily_at (ms)
  reasoning TEXT NOT NULL               -- '' = the server decides, 'low', 'high'
);
