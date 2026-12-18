-- Which Overview sections each person sees, in their order. No row = the default layout.
CREATE TABLE overview_layouts (
  user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
  sections TEXT NOT NULL,
  updated_at INTEGER NOT NULL
);
