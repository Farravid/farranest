-- The homelab map's diagrams (internal/diagrams): archify's IR and page for
-- each, and the story page when it has one. by: rules (built by the hub) or
-- ai (the diagrams agent). The map's state (facts of the last good
-- generation, last run) lives in kv under map.state.
CREATE TABLE map_diagrams (
  name TEXT PRIMARY KEY,
  type TEXT NOT NULL,
  title TEXT NOT NULL,
  ir TEXT NOT NULL,
  html TEXT NOT NULL,
  story TEXT NOT NULL DEFAULT '',
  stage TEXT NOT NULL DEFAULT '',
  generated_at INTEGER NOT NULL,
  by TEXT NOT NULL,
  model TEXT NOT NULL DEFAULT '',
  position INTEGER NOT NULL DEFAULT 0
);
