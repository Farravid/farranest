-- Tools of the agents outside the chat (ARCHITECTURE.md «Herramientas de los
-- agentes»): what each call consulted and the action it asked the pilot for.
ALTER TABLE agent_activity ADD COLUMN tools TEXT NOT NULL DEFAULT '';   -- JSON [{tool, note}] in order; note '' = it went well
ALTER TABLE agent_activity ADD COLUMN action TEXT NOT NULL DEFAULT '';  -- Farranest's words for the action asked for and what became of it
ALTER TABLE agent_activity ADD COLUMN action_id INTEGER;               -- pilot_actions.id (NULL: none, or refused)
CREATE INDEX agent_activity_action ON agent_activity(action_id);

-- The vigilante's diagnosis of an incident: one, and one follow-up when what
-- it asked for didn't fix it. Incidents that started together share a run.
CREATE TABLE incident_diagnoses (
  incident_id INTEGER NOT NULL REFERENCES incidents(id) ON DELETE CASCADE,
  kind        TEXT NOT NULL,              -- diagnostico | seguimiento
  state       TEXT NOT NULL,              -- pending | done | failed
  at          INTEGER NOT NULL,
  summary     TEXT NOT NULL DEFAULT '',   -- one line
  body        TEXT NOT NULL DEFAULT '',   -- JSON: cause, confidence, evidence, recommendation
  action      TEXT NOT NULL DEFAULT '',   -- Farranest's words for the action asked for
  action_id   INTEGER,                    -- pilot_actions.id
  model       TEXT NOT NULL DEFAULT '',
  error       TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (incident_id, kind)
);
CREATE INDEX incident_diagnoses_at ON incident_diagnoses(at);

-- Spend on paid models (Anthropic, or a server outside home): the tokens each
-- call took as the server reports them, and a monthly budget per agent
-- (0 = no limit). Over the budget, the agent uses Settings › AI if that is at
-- home, or Farranest's rules.
ALTER TABLE agent_activity ADD COLUMN tokens INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_activity ADD COLUMN paid INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_versions ADD COLUMN budget INTEGER NOT NULL DEFAULT 0;
