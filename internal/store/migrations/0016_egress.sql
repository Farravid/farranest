-- Homelab map: connections to public addresses each agent saw, by owner
-- (container, systemd unit or process). Tells what reaches internet and
-- whether it does so through a VPN. Kept 7 days (fleet.Compact).
CREATE TABLE egress_flows (
  machine_id INTEGER NOT NULL,
  owner_kind TEXT NOT NULL, -- container | unit | process
  owner      TEXT NOT NULL, -- container name, unit name or process name
  proto      TEXT NOT NULL, -- tcp | udp
  remote     TEXT NOT NULL, -- ip:port
  first_at   INTEGER NOT NULL,
  last_at    INTEGER NOT NULL,
  seen       INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (machine_id, owner_kind, owner, proto, remote)
);
CREATE INDEX egress_flows_last ON egress_flows(last_at);

-- Since when each machine's agent has been reporting egress, so «not seen
-- going out» can say over how long.
CREATE TABLE egress_watch (
  machine_id INTEGER PRIMARY KEY,
  since      INTEGER NOT NULL,
  last_at    INTEGER NOT NULL
);
