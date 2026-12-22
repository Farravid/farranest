-- power_set: a person chose the guest's power. Without it, a guest whose
-- machine (linked by MAC address) is switched off now and then is too.
-- Choices made before this column are in the audit log.
ALTER TABLE proxmox_objects ADD COLUMN power_set INTEGER NOT NULL DEFAULT 0;
UPDATE proxmox_objects SET power_set=1
	WHERE 'proxmox:' || ref IN (SELECT target FROM audit WHERE action='proxmox.power');

-- guest: the guest ("qemu/101") the machine was last linked to by MAC
-- address; '' for none. It keeps the link while the address cannot be read
-- again, and tells copies with the same address apart once all are stopped.
ALTER TABLE proxmox_links ADD COLUMN guest TEXT NOT NULL DEFAULT '';
