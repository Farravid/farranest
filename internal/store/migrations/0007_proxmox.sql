-- What Farranest remembers about each Proxmox VE object it watches: the API
-- itself ("api"), a node ("node/pve1") or a guest ("qemu/101", "lxc/200").
-- power: a guest that a person stops on purpose is "intermittent" (stopped is
-- off, not down). monitor_id is its system monitor; watch=0 once a person
-- deleted that monitor, so it is not created again.
CREATE TABLE proxmox_objects (
	ref        TEXT PRIMARY KEY,
	power      TEXT NOT NULL DEFAULT 'always',
	monitor_id INTEGER,
	watch      INTEGER NOT NULL DEFAULT 1,
	first_seen INTEGER NOT NULL
);
