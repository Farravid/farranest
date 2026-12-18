-- Phase 7: the homelab map (ARCHITECTURE.md, «Fase 7: Mapa del homelab»).
-- The last map, so a restart doesn't count everything as new.
CREATE TABLE homelab_state (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  version INTEGER NOT NULL,
  graph TEXT NOT NULL,          -- facts-only graph JSON
  built_at INTEGER NOT NULL
);

-- What changed, for «qué ha cambiado desde ayer» (30 days).
CREATE TABLE homelab_changes (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  at INTEGER NOT NULL,
  kind TEXT NOT NULL,           -- node_added | node_removed | status_changed | label_changed | edge_added | edge_removed
  node_id TEXT,
  edge_id TEXT,
  label TEXT NOT NULL DEFAULT '',
  from_v TEXT,
  to_v TEXT,
  summary TEXT NOT NULL DEFAULT '',
  payload TEXT                  -- the node or edge as it was
);
CREATE INDEX homelab_changes_at ON homelab_changes(at);
CREATE INDEX homelab_changes_node ON homelab_changes(node_id, at);

-- Positions a person pinned on the map.
CREATE TABLE homelab_positions (
  node_id TEXT PRIMARY KEY,
  x REAL NOT NULL,
  y REAL NOT NULL,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL DEFAULT ''
);

-- A person's verdict on a deduced edge: confirm | dismiss.
CREATE TABLE homelab_decisions (
  edge_id TEXT PRIMARY KEY,
  verdict TEXT NOT NULL,
  decided_at INTEGER NOT NULL,
  decided_by TEXT NOT NULL DEFAULT '',
  edge TEXT NOT NULL DEFAULT ''
);

-- The last validated AI layer.
CREATE TABLE homelab_ai (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  hash TEXT NOT NULL,
  result TEXT NOT NULL,
  at INTEGER NOT NULL,
  error TEXT
);

-- Disponibilidad dependencies Farranest added from fact edges, so an undone one
-- isn't added again.
CREATE TABLE homelab_parents (
  child INTEGER NOT NULL,
  parent INTEGER NOT NULL,
  state TEXT NOT NULL,          -- added | undone
  at INTEGER NOT NULL,
  PRIMARY KEY (child, parent)
);
