-- The monitors the configuration file declares, by their key in it. active=0:
-- the entry is no longer in the file. The row stays, so an entry that comes
-- back gets its monitor, with its history, instead of a new one.
CREATE TABLE config_monitors (
	key        TEXT PRIMARY KEY,
	monitor_id INTEGER NOT NULL UNIQUE REFERENCES monitors(id) ON DELETE CASCADE,
	active     INTEGER NOT NULL DEFAULT 1,
	-- The entry's "adopt" when it was last applied, so each number is acted on once.
	adopt      INTEGER NOT NULL DEFAULT 0
);
