-- The activity of the chat kept the title of the conversation, which is what the
-- person wrote, and anyone who may read sees the activity.
UPDATE agent_activity SET subject='Conversation' WHERE agent='assistant' AND mode='chat';
