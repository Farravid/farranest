Responses of the Proxmox VE API, written from the schema in the official API
viewer (https://pve.proxmox.com/pve-docs/api-viewer/, `GET /cluster/resources`,
`GET /access/permissions`, `GET /version`), not captured from an installation.
Proxmox wraps every answer in `{"data": …}` and sends booleans as 0/1.
Names and addresses are invented.
`permissions_vms_only.json` is a token that sees the guests (VM.Audit on /vms) but not the nodes.
