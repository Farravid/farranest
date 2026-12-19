-- A person can acknowledge an incident (no more notices about it until it
-- resolves) or silence it until a time. Both only quiet the people's
-- channels (ntfy, shoutrrr); the webhook keeps every event.
ALTER TABLE incidents ADD COLUMN acked_at INTEGER;
ALTER TABLE incidents ADD COLUMN acked_by TEXT NOT NULL DEFAULT '';
ALTER TABLE incidents ADD COLUMN silenced_until INTEGER;

-- Windows Farranest opens by itself around an update or a container action
-- are quiet: no notice when they start and end. Windows people plan are
-- announced.
ALTER TABLE maintenance ADD COLUMN quiet INTEGER NOT NULL DEFAULT 0;
