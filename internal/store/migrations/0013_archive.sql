-- Phase 8: archived services (monitors keep archivedAt in their config JSON).
ALTER TABLE services ADD COLUMN archived_at INTEGER;
-- Monitors this service archived along with it, restored on unarchive.
ALTER TABLE services ADD COLUMN archived_monitors TEXT NOT NULL DEFAULT '[]';
