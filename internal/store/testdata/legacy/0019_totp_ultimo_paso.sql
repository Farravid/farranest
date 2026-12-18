-- The last 30 s TOTP step a user signed in with: the same code (or an older
-- one still inside the ±30 s window) can't be used again.
ALTER TABLE users ADD COLUMN totp_last_step INTEGER NOT NULL DEFAULT 0;
