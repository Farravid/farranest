-- Phase 4: devices on the LAN seen by farranest-scanner (ARCHITECTURE.md, «Network scanner»).
CREATE TABLE devices (
  mac TEXT PRIMARY KEY,                 -- aa:bb:cc:dd:ee:ff
  ip TEXT NOT NULL DEFAULT '',
  vendor TEXT NOT NULL DEFAULT '',
  random INTEGER NOT NULL DEFAULT 0,
  mdns TEXT NOT NULL DEFAULT '',
  netbios TEXT NOT NULL DEFAULT '',
  dns TEXT NOT NULL DEFAULT '',
  name TEXT NOT NULL DEFAULT '',         -- set by a person, wins over deduced names
  notes TEXT NOT NULL DEFAULT '',
  grp TEXT NOT NULL DEFAULT '',
  known INTEGER NOT NULL DEFAULT 0,
  muted INTEGER NOT NULL DEFAULT 0,
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  last_scan INTEGER NOT NULL DEFAULT 0,  -- sequence number of the last scan that saw it
  rtt_ms REAL,
  via TEXT NOT NULL DEFAULT '[]',
  alerted_at INTEGER                    -- the one unknown-device alert was sent
);

CREATE TABLE device_ips (
  mac TEXT NOT NULL REFERENCES devices(mac) ON DELETE CASCADE,
  ip TEXT NOT NULL,
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  PRIMARY KEY (mac, ip)
) WITHOUT ROWID;
