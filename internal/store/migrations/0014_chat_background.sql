-- A chat turn belongs to the hub, not to the page that asked for it.
-- turn_at: when the turn under way began (ms); 0 = none. One left here when
-- Farranest starts was cut by the restart.
ALTER TABLE chat_conversations ADD COLUMN turn_at INTEGER NOT NULL DEFAULT 0;
-- during: the person wrote it while a turn was running. It belongs to that turn:
-- it does not start the count of what may be done without asking again.
ALTER TABLE chat_messages ADD COLUMN during INTEGER NOT NULL DEFAULT 0;
