-- Phase 6: the in-panel AI chat (ARCHITECTURE.md, «Fase 6: Chat con IA»).
-- Conversations belong to one person; nobody else reads them.
CREATE TABLE chat_conversations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER NOT NULL,
  title TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX chat_conversations_user ON chat_conversations(user_id, updated_at);

CREATE TABLE chat_messages (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
  role TEXT NOT NULL,                 -- user | assistant | tool (tool results are internal)
  text TEXT NOT NULL DEFAULT '',
  calls TEXT NOT NULL DEFAULT '[]',   -- assistant: the tool calls as the API shows them
  call_id TEXT NOT NULL DEFAULT '',   -- tool: the call it answers
  tool_name TEXT NOT NULL DEFAULT '',
  error TEXT,
  created_at INTEGER NOT NULL
);
CREATE INDEX chat_messages_conv ON chat_messages(conversation_id, id);

-- Confirmation cards: a tool with an effect waits here for the person.
CREATE TABLE chat_actions (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  conversation_id INTEGER NOT NULL REFERENCES chat_conversations(id) ON DELETE CASCADE,
  message_id INTEGER NOT NULL,
  call_id TEXT NOT NULL,
  tool TEXT NOT NULL,
  args TEXT NOT NULL,
  state TEXT NOT NULL DEFAULT 'pending', -- pending | confirmed | rejected | expired | approval | failed
  created_at INTEGER NOT NULL,
  decided_at INTEGER
);
CREATE INDEX chat_actions_conv ON chat_actions(conversation_id, state);
