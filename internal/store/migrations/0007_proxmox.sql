-- What Farranest remembers about each Proxmox VE object it watches: the API
-- itself ("api"), a node ("node/pve1") or a guest ("qemu/101", "lxc/200").
-- power: a guest that a person stops on purpose is "intermittent" (stopped is
-- off, not down). monitor_id is its system monitor; watch=0 once a person
-- deleted that monitor, so it is not created again. rtime is when Proxmox
-- registered the guest (0: unknown): Proxmox reuses VMIDs, and a new guest
-- with an old VMID must not inherit the old one's settings.
CREATE TABLE proxmox_objects (
	ref        TEXT PRIMARY KEY,
	power      TEXT NOT NULL DEFAULT 'always',
	monitor_id INTEGER,
	watch      INTEGER NOT NULL DEFAULT 1,
	rtime      INTEGER NOT NULL DEFAULT 0,
	first_seen INTEGER NOT NULL
);

-- The parents Farranest gave a machine's monitor because the machine runs in
-- a Proxmox guest (JSON array of monitor ids): only these are taken away when
-- the link changes; parents a person chose stay.
CREATE TABLE proxmox_links (
	machine_id INTEGER PRIMARY KEY,
	parents    TEXT NOT NULL
);
