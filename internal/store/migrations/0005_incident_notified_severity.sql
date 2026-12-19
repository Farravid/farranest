-- The highest severity people were told about for an incident: its
-- recovery is routed with it, so every channel that got the outage gets the
-- recovery too ("" = nobody was told).
ALTER TABLE incidents ADD COLUMN notified_severity TEXT NOT NULL DEFAULT '';
