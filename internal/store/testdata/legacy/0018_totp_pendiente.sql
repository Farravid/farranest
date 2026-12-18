-- TOTP being set up waits here until its first code is right, so starting
-- over never turns off the second step in use.
ALTER TABLE users ADD COLUMN totp_pending TEXT NOT NULL DEFAULT '';
