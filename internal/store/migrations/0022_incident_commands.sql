-- The command a person approved for an incident, among what was tried on it.
ALTER TABLE incident_remediations ADD COLUMN command_id INTEGER;
