-- Fine-grained permissions shared by web sessions and API keys (ARCHITECTURE.md, «Permisos»).
ALTER TABLE users ADD COLUMN scopes TEXT NOT NULL DEFAULT '[]';
UPDATE users SET scopes = '["read","logs","restart","update","destructive","admin"]' WHERE role = 'admin';
UPDATE users SET scopes = '["read"]' WHERE role = 'viewer';

CREATE TABLE api_keys (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL UNIQUE COLLATE NOCASE,
  prefix TEXT NOT NULL UNIQUE,
  secret_hash BLOB NOT NULL,
  scopes TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  created_by TEXT NOT NULL DEFAULT '',
  last_used_at INTEGER,
  expires_at INTEGER
);

ALTER TABLE audit ADD COLUMN actor_kind TEXT NOT NULL DEFAULT 'user';
UPDATE audit SET actor_kind = 'system' WHERE actor = 'sistema';

-- Agent-facing alert kind (container_stopped, restart_loop, push_missing…).
ALTER TABLE incidents ADD COLUMN kind TEXT NOT NULL DEFAULT 'down';

-- Discovery from the Caddyfile and systemd: what to probe and how it is guarded.
ALTER TABLE discovered ADD COLUMN check_url TEXT NOT NULL DEFAULT '';
ALTER TABLE discovered ADD COLUMN protected INTEGER NOT NULL DEFAULT 0;
ALTER TABLE discovered ADD COLUMN unit TEXT NOT NULL DEFAULT '';
ALTER TABLE discovered ADD COLUMN container TEXT NOT NULL DEFAULT '';
