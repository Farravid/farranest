-- What the update agent (internal/updates/agent.go) said before an automatic
-- update of a container to a tag: «seguir» or «esperar» (a person looks), and
-- what to check after it. Its reviews after the update are steps of the run.
CREATE TABLE update_reviews (
  container_id TEXT NOT NULL,
  tag          TEXT NOT NULL,
  verdict      TEXT NOT NULL, -- seguir | esperar
  text         TEXT NOT NULL,
  checks       TEXT NOT NULL DEFAULT '[]', -- JSON array of strings
  by           TEXT NOT NULL, -- ia | reglas
  at           INTEGER NOT NULL,
  PRIMARY KEY (container_id, tag)
);
