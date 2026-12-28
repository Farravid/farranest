-- What a person marked as "hands off": nothing changes it without asking.
-- ref is the id of the service, machine or monitor, or "<machineId>:<name>".
CREATE TABLE hands_off (
  kind TEXT NOT NULL CHECK (kind IN ('service','container','machine','monitor')),
  ref  TEXT NOT NULL,
  at   INTEGER NOT NULL,
  by   TEXT NOT NULL,
  PRIMARY KEY (kind, ref)
);
-- What the action's resource was like when its approval was prepared.
ALTER TABLE pilot_actions ADD COLUMN seen TEXT NOT NULL DEFAULT '';
