-- A diagnosis the AI could not make is asked again while its incident is
-- open: how many times it failed, and when it is asked next (NULL: never).
ALTER TABLE incident_diagnoses ADD COLUMN tries INTEGER NOT NULL DEFAULT 0;
ALTER TABLE incident_diagnoses ADD COLUMN retry_at INTEGER;
