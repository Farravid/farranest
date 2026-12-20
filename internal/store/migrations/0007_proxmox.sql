-- What Farranest remembers about each Proxmox VE object it watches: the API
-- itself ("api"), a node ("node/pve1") or a guest ("qemu/101", "lxc/200").
-- power: a guest that a person stops on purpose is "intermittent" (stopped is
-- off, not down). monitor_id is its system monitor; watch=0 once a person
-- deleted that monitor, so it is not created again. rtime is when Proxmox
-- registered the guest (0: unknown) and name its last name (for "api", the
-- API's URL): Proxmox reuses VMIDs, and a new guest with an old VMID must not
-- inherit the old one's settings. parents: the parents Farranest gave the
-- monitor (JSON array), so the ones a person adds stay. missing_reads and
-- missing_since count the reads that did not include it: only after several,
-- and some minutes, is its monitor deleted; the row stays, so a guest that
-- comes back keeps its settings.
CREATE TABLE proxmox_objects (
	ref           TEXT PRIMARY KEY,
	power         TEXT NOT NULL DEFAULT 'always',
	monitor_id    INTEGER,
	watch         INTEGER NOT NULL DEFAULT 1,
	rtime         INTEGER NOT NULL DEFAULT 0,
	name          TEXT NOT NULL DEFAULT '',
	parents       TEXT NOT NULL DEFAULT '[]',
	missing_reads INTEGER NOT NULL DEFAULT 0,
	missing_since INTEGER NOT NULL DEFAULT 0,
	first_seen    INTEGER NOT NULL
);

-- The parents Farranest gave a machine's monitor because the machine runs in
-- a Proxmox guest (JSON array of monitor ids): only these are taken away when
-- the link changes; parents a person chose stay.
CREATE TABLE proxmox_links (
	machine_id INTEGER PRIMARY KEY,
	parents    TEXT NOT NULL
);
