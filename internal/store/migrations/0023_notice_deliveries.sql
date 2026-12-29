-- Notices on their way to a channel (ARCHITECTURE.md, "Notifications"). A row
-- goes away when its channel takes the notice or the queue gives it up.
CREATE TABLE notice_deliveries(
  id INTEGER PRIMARY KEY,
  channel TEXT NOT NULL,               -- ntfy, webhook or shoutrrr:<id>; its settings are read when sending
  notice TEXT NOT NULL,                -- sealed JSON: it can carry approval links
  queued_at INTEGER NOT NULL
);
