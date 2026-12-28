-- The image a person gives a service's card. Apart from services, so that
-- listing them does not read it; hash goes before data for the same reason.
CREATE TABLE service_images (
  service_id INTEGER PRIMARY KEY REFERENCES services(id) ON DELETE CASCADE,
  hash TEXT NOT NULL,
  type TEXT NOT NULL,
  data BLOB NOT NULL
);
