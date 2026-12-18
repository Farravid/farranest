-- One-time tokens (sha256) for the ntfy buttons that approve or reject an
-- action an agent proposed (ARCHITECTURE.md, «Vigilante»); they die with the
-- decision.
ALTER TABLE pilot_actions ADD COLUMN approve_token BLOB;
ALTER TABLE pilot_actions ADD COLUMN reject_token BLOB;
