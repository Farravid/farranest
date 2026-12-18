-- Homelab map: what a person said about the machines Farranest cannot work out by
-- itself. A row makes the node a machine of the homelab (a LAN device that is
-- a server, a mini-PC…); parent is the machine it runs on (a VM on its host),
-- NULL when it stands on its own.
CREATE TABLE homelab_hosts (
  node_id    TEXT PRIMARY KEY,
  parent     TEXT,
  updated_at INTEGER NOT NULL,
  updated_by TEXT NOT NULL DEFAULT ''
);
