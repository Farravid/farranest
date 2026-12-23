-- login: what a person says on the card about how the app is opened: a
-- sign-in service ("Authelia"), "none" for no sign-in, or '' to go by the
-- container's farranest.login label and the proxy.
ALTER TABLE services ADD COLUMN login TEXT NOT NULL DEFAULT '';
