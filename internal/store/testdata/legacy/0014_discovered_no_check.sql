-- Docker candidates whose port is published only on the host's loopback: why
-- there is no HTTP check (Farranest, in its own container, can't reach it).
ALTER TABLE discovered ADD COLUMN no_check TEXT NOT NULL DEFAULT '';
