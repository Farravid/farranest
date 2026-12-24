Responses of the Proxmox VE API, written from the schema in the official API
viewer (https://pve.proxmox.com/pve-docs/api-viewer/, `GET /cluster/resources`,
`GET /access/permissions`, `GET /version`), not captured from an installation.
Proxmox wraps every answer in `{"data": …}` and sends booleans as 0/1.
Names and addresses are invented.
`GET /access/permissions` always covers `/`, `/access`, `/access/groups`,
`/nodes`, `/pool`, `/sdn`, `/storage` and `/vms`, inherited privileges
included, plus the paths named in an ACL or a pool, and leaves out those where
the token has no privilege (`get_effective_permissions` in pve-access-control).
`permissions_auditor.json` is PVEAuditor on `/`; `permissions_vms_noaccess.json`
is the same with NoAccess on `/vms`; `permissions_vms_only.json` has VM.Audit
on `/vms` and no Sys.Audit; `permissions_start.json`
is the auditor's with VM.PowerMgmt on `/vms`.
