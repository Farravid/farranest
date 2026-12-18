-- The AI agents' activity (internal/perfiles, ARCHITECTURE.md «Agentes y
-- perfiles»): one row per call, and the corrections people make to what an
-- agent decided. Both are kept 90 days.
CREATE TABLE agent_activity (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  agent       TEXT NOT NULL,
  mode        TEXT NOT NULL,
  at          INTEGER NOT NULL,
  subject     TEXT NOT NULL DEFAULT '',  -- for a person: «immich 2.3 → 2.4»
  link        TEXT NOT NULL DEFAULT '',  -- route of the web ('' = none)
  ref         TEXT NOT NULL DEFAULT '',  -- the object, so a correction finds the call
  model       TEXT NOT NULL DEFAULT '',  -- 'reglas': Farranest's rules decided without the AI
  duration_ms INTEGER NOT NULL DEFAULT 0,
  verdict     TEXT NOT NULL DEFAULT '',
  error       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX agent_activity_agent_at ON agent_activity(agent, at);
CREATE INDEX agent_activity_ref ON agent_activity(agent, mode, ref);

CREATE TABLE agent_corrections (
  id          INTEGER PRIMARY KEY AUTOINCREMENT,
  activity_id INTEGER,                   -- the call it corrects (NULL: not found)
  agent       TEXT NOT NULL,
  mode        TEXT NOT NULL,
  at          INTEGER NOT NULL,
  by          TEXT NOT NULL,
  kind        TEXT NOT NULL,             -- aplicada_en_espera | arreglo_descartado
  summary     TEXT NOT NULL,
  link        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX agent_corrections_agent_at ON agent_corrections(agent, at);
CREATE INDEX agent_corrections_activity ON agent_corrections(activity_id);

-- How far an agent may go: 'propone' (the only behaviour today) or
-- 'automatico' (stored with the version, not used yet).
ALTER TABLE agent_versions ADD COLUMN autonomy TEXT NOT NULL DEFAULT 'propone';

-- The seven agents became three: chat is now asistente;
-- riesgo, arreglos, sistema and the old actualizaciones are modes of
-- actualizaciones, and mapa and piloto of inventario. A criterio written for
-- one old agent can't stand for the merged one (it would drop the rules of
-- the other modes), so those versions stay under «retirado:<id>», out of the
-- page, for whoever wants to carry a change over by hand. None existed in
-- production when this ran.
UPDATE agent_versions SET agent='asistente' WHERE agent='chat';
UPDATE agent_versions SET agent='retirado:' || agent WHERE agent IN ('actualizaciones','riesgo','arreglos','sistema','mapa','piloto');
