-- The highest severity people were told about for an incident: its
-- recovery is routed with it, so every channel that got the outage gets the
-- recovery too ("" = nobody was told).
ALTER TABLE incidents ADD COLUMN notified_severity TEXT NOT NULL DEFAULT '';
-- Open incidents already notified: down was critical, degraded a warning.
UPDATE incidents SET notified_severity = CASE status WHEN 'down' THEN 'critical' ELSE 'warning' END
WHERE ended_at IS NULL AND notified = 1;
