-- What each agent call said and read (internal/perfiles, ARCHITECTURE.md
-- «Registro de las llamadas»): the message in (not the system prompt), every
-- tool call with its result, and the final answer. Kept 30 days; the activity
-- row it hangs from lasts 90.
CREATE TABLE agent_calls (
  activity_id INTEGER PRIMARY KEY REFERENCES agent_activity(id) ON DELETE CASCADE,
  at          INTEGER NOT NULL,
  input       TEXT NOT NULL,
  steps       TEXT NOT NULL DEFAULT '',  -- JSON [{tool, args, result}] in order
  output      TEXT NOT NULL DEFAULT ''
);
CREATE INDEX agent_calls_at ON agent_calls(at);
