-- Presence of known devices (internal/network): which ones are watched,
-- since when a device has been away, and the timeline behind its page.
ALTER TABLE devices ADD COLUMN watch INTEGER NOT NULL DEFAULT 0;        -- alert when it goes away and comes back
ALTER TABLE devices ADD COLUMN away_since INTEGER;                      -- last time seen before it missed two sweeps; NULL while present
ALTER TABLE devices ADD COLUMN away_alerted INTEGER NOT NULL DEFAULT 0; -- the "went away" notice was sent for this absence
ALTER TABLE devices ADD COLUMN back_pending INTEGER;                    -- ms it was away: its "back" notice waits for a maintenance window to close

-- One row per change: away (at = when it was last seen), back, ip (ip = new
-- address, prev_ip = the one before). Rows older than the retention are
-- deleted on every sweep.
CREATE TABLE device_events (
  id INTEGER PRIMARY KEY,
  mac TEXT NOT NULL REFERENCES devices(mac) ON DELETE CASCADE,
  at INTEGER NOT NULL,
  kind TEXT NOT NULL,
  ip TEXT NOT NULL DEFAULT '',
  prev_ip TEXT NOT NULL DEFAULT ''
);
CREATE INDEX device_events_mac_at ON device_events(mac, at);
CREATE INDEX device_events_at ON device_events(at);
