-- What fixed each problem, for the next time it happens (internal/memory).
CREATE TABLE notes (
  id INTEGER PRIMARY KEY,
  monitor_id INTEGER NOT NULL,             -- the resource; not a foreign key: its notes outlive it 30 days
  symptom_key TEXT NOT NULL DEFAULT '',    -- class of symptom, given by code
  symptom TEXT NOT NULL DEFAULT '',
  cause TEXT NOT NULL DEFAULT '',
  proof TEXT NOT NULL DEFAULT '',          -- a quote of a log, redacted
  fix_key TEXT NOT NULL DEFAULT '',
  fix TEXT NOT NULL DEFAULT '',
  thing TEXT NOT NULL DEFAULT '',          -- the monitor's own container, a unit or a guest, when the fix acted on one
  checked TEXT NOT NULL DEFAULT '',
  text TEXT NOT NULL DEFAULT '',           -- a person's own words, in place of the fields
  origin TEXT NOT NULL CHECK (origin IN ('agent','person')),
  state TEXT NOT NULL CHECK (state IN ('active','proposed','doubtful','discarded')),
  incident_id INTEGER,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  used_at INTEGER,
  uses INTEGER NOT NULL DEFAULT 0,
  gone_at INTEGER                          -- when its monitor was found deleted
);
CREATE INDEX notes_by_monitor ON notes(monitor_id, symptom_key);
CREATE INDEX notes_by_symptom ON notes(symptom_key, state);
CREATE INDEX notes_by_incident ON notes(incident_id);

-- Which notes the diagnosis of an incident carried: if their fix fails there,
-- they are in doubt.
CREATE TABLE note_uses (
  note_id INTEGER NOT NULL REFERENCES notes(id) ON DELETE CASCADE,
  incident_id INTEGER NOT NULL,
  at INTEGER NOT NULL,
  PRIMARY KEY (note_id, incident_id)
) WITHOUT ROWID;

-- What a person decided about each skill learned from notes.
CREATE TABLE note_skills (
  name TEXT PRIMARY KEY,
  state TEXT NOT NULL CHECK (state IN ('approved','dismissed')),
  at INTEGER NOT NULL
);
