-- page: the page the person had open when they wrote, which tells the assistant's
-- actions apart: on it they don't need asking (ARCHITECTURE.md, «Action classes»).
ALTER TABLE chat_messages ADD COLUMN page TEXT NOT NULL DEFAULT '';
