-- MCP servers that a person added (ARCHITECTURE.md, "Outside tools").
CREATE TABLE outside_servers(
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  slug TEXT NOT NULL UNIQUE,           -- prefix of its tools; never changes
  url TEXT NOT NULL,
  home INTEGER NOT NULL DEFAULT 0,     -- it was on the home network when its address was typed
  secret TEXT NOT NULL DEFAULT '',     -- sealed JSON: token and headers
  headers TEXT NOT NULL DEFAULT '[]',  -- names only, to show them
  has_token INTEGER NOT NULL DEFAULT 0,
  checked_at INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);

CREATE TABLE outside_tools(
  server_id INTEGER NOT NULL REFERENCES outside_servers(id) ON DELETE CASCADE,
  name TEXT NOT NULL,                  -- as its server calls it
  alias TEXT NOT NULL UNIQUE,          -- as the agents call it
  seen TEXT NOT NULL DEFAULT '',       -- its definition the last time; '' = the server no longer has it
  approved TEXT NOT NULL DEFAULT '',   -- the definition a person approved; it works only while both are the same
  agents TEXT NOT NULL DEFAULT '[]',   -- who may use it
  PRIMARY KEY(server_id, name)
);
