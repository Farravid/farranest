-- Disk health (SMART) each agent reports. smart_disks keeps the last reading
-- of each disk; smart_history one row per reading, for the temperature chart
-- and to see a counter rise (reallocated, pending, CRC…). History kept one
-- year; a disk not seen for 30 days is forgotten (fleet.pruneSmart).
CREATE TABLE smart_disks (
  machine_id INTEGER NOT NULL,
  disk_id    TEXT NOT NULL,
  data       TEXT NOT NULL, -- agentproto.SmartDisk
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (machine_id, disk_id)
);

CREATE TABLE smart_history (
  machine_id INTEGER NOT NULL,
  disk_id    TEXT NOT NULL,
  t          INTEGER NOT NULL,
  temp       REAL,
  counters   TEXT NOT NULL, -- JSON {"reallocated": 0, "crc": 3, …}
  PRIMARY KEY (machine_id, disk_id, t)
);
CREATE INDEX smart_history_t ON smart_history(t);
