-- power_set: a person chose the guest's power. Without it, a guest with the
-- MAC address of a machine that a person marked as switched off now and then
-- is too.
-- Choices made before this column are in the audit log.
ALTER TABLE proxmox_objects ADD COLUMN power_set INTEGER NOT NULL DEFAULT 0;
UPDATE proxmox_objects SET power_set=1
	WHERE 'proxmox:' || ref IN (SELECT target FROM audit WHERE action='proxmox.power');
-- power_from: the machine the guest follows (0 for none). It keeps the guest
-- following while its address cannot be read, and tells when it starts to.
ALTER TABLE proxmox_objects ADD COLUMN power_from INTEGER NOT NULL DEFAULT 0;

-- guest: the guest ("qemu/101") the machine was last linked to by MAC
-- address; '' for none. It keeps the link while the address cannot be read
-- again, and tells copies with the same address apart once all are stopped.
ALTER TABLE proxmox_links ADD COLUMN guest TEXT NOT NULL DEFAULT '';
