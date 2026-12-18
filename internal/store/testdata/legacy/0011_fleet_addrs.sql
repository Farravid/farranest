-- Phase 7: each machine's addresses and default gateway, as its agent reports them (homelab map).
ALTER TABLE machines ADD COLUMN addrs TEXT NOT NULL DEFAULT '[]';
ALTER TABLE machines ADD COLUMN gateway TEXT NOT NULL DEFAULT '';
