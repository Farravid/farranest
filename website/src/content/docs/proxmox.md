---
title: Proxmox VE
description: Watch the nodes, VMs and containers of a Proxmox VE cluster through its API, read-only, without installing anything in the guests.
---

Farranest can read a Proxmox VE cluster through its API: every node, VM and LXC container, with its state, CPU, memory, disk, uptime and tags, and the storage the cluster reports. Nothing is installed inside the guests, and the API token only needs to read.

The guests appear in *Infrastructure → Machines*, under the machines that run a Farranest agent, grouped by node. Each node and each guest gets a monitor that follows the same alert rules as any other check.

## Create a read-only token

Farranest needs an API token with the **PVEAuditor** role, the built-in role that can see everything and change nothing. Run this on any node, as root:

```sh
pveum user add farranest@pve
pveum aclmod / -user farranest@pve -role PVEAuditor
pveum user token add farranest@pve monitor --privsep 1
pveum aclmod / -token 'farranest@pve!monitor' -role PVEAuditor
```

The third command prints the token's secret, a UUID, once. Copy it.

With `--privsep 1` the token has only the permissions you give it, not the user's. You can also do the same in the web interface, under *Datacenter → Permissions*.

Farranest reads the token's permissions (`GET /access/permissions`) when it connects, whenever the address, token ID or secret changes, and every 10 minutes. If the token holds any privilege that is not an `.Audit` one, such as `VM.PowerMgmt` or `Datastore.Allocate`, Farranest refuses to use it: the connection shows the privileges it found and reads nothing until you give it a read-only token. A token from `root@pam` without privilege separation is refused for the same reason.

## Connect

In *Settings → Proxmox VE*:

- **Address**: the API of any node, such as `https://pve.home.arpa:8006`. Only `https://` is accepted, so the token never travels in clear.
- **Token ID**: `user@realm!name`, for example `farranest@pve!monitor`.
- **Secret**: the token's UUID. It is stored encrypted with `FARRANEST_SECRET_KEY` and never sent back to the browser or the API. Leave it blank to keep the saved one. If you change the address to another server, or the token ID, Farranest asks for the secret again.
- **Certificate**: Proxmox uses a self-signed certificate unless you set up your own, so Farranest needs to know which one to trust. Paste either its **fingerprint** (SHA-256, shown in the node's *System → Certificates*, or with `pvenode cert info` on the node) or the **CA** that signed it, in PEM. With a fingerprint, Farranest accepts exactly that certificate and no other, whatever name it carries. With neither, the system's trusted authorities are used, which only works with a certificate from a public CA.

**Test** tries the connection without saving it and says how many nodes and guests it sees, or what went wrong. With a token that can change things it stops after reading the permissions, and lists the privileges to remove. When the certificate is not trusted, the message includes the fingerprint the server presented; compare it with the one Proxmox shows before you paste it.

## What Farranest reads

Every 30 seconds Farranest makes one request, `GET /cluster/resources`, which returns every node, guest and storage of the cluster at once. It does not ask each guest separately, so a cluster with a hundred guests costs the same request as one with three. The token's permissions and the Proxmox version are read every 10 minutes.

- **Nodes**: online or offline, CPU, memory and uptime.
- **VMs and containers**: running or stopped, CPU (as a share of the guest's own cores), memory, disk, uptime and tags. Templates are left out. Proxmox does not report the disk use of a VM without its guest agent, so a VM usually shows only its disk size.
- **Storage**: used and total space of each storage on each node, including Proxmox Backup Server storages.

Farranest does not read the backups stored in Proxmox Backup Server through Proxmox VE: that would take one request per storage and node on every read. The `vzdump` and PBS jobs are already covered by the agent; see [Backups with restic](../backups/).

## Monitors and alerts

Farranest creates one system monitor for the API itself, one per node and one per guest, and keeps them in step with the cluster: a guest that moves to another node, or is renamed, keeps its monitor. They nest, so that a dead host sends one notice instead of one per guest:

- The **API** monitor fails when Proxmox does not answer, refuses the token or the token can change things.
- A **node** depends on the API, and fails when Proxmox reports it offline.
- A **guest** depends on its node. It fails when it is stopped and must always run. A guest on an offline node, or one Proxmox holds with a lock (a stop-mode backup, a migration, a snapshot), is not counted as down.

Confirmation, notices, severity, maintenance windows, acknowledging and silencing work as for every other monitor: a stopped guest is down, and its notice is critical. See [Notifications](../notifications/).

### Guests that are stopped on purpose

Some guests are switched off most of the time: a Windows VM for games, a test machine. Mark them **Stopped now and then** from the guest's menu in *Infrastructure → Machines*. For a guest that runs a Farranest agent, the menu opens from the guest badge on the machine's row. Stopped is then off, not down: no incident, no notice, and the time off does not count against availability. When the guest starts again it is checked as usual.

A guest that is already stopped the first time Farranest sees it is marked that way; change it if it should always run.

If you delete one of these monitors, Farranest does not create it again while the guest exists.

A guest or node that disappears from the cluster is forgotten: Farranest deletes its monitor, with its history, and its settings, without an alert. Proxmox reuses VMIDs, so a new guest that takes the VMID of a deleted one starts clean, always running, rather than inheriting the old guest's settings. Farranest tells them apart by the registration time Proxmox VE 9 reports for each guest. If the address now points to another cluster (none of the nodes it knew are there), it forgets every node and guest and starts again; the API monitor stays.

## Guests that also run an agent

If a VM or container runs a Farranest agent, it is shown once, as a machine, with a badge that says which guest and node it is. Farranest links them when the guest's name is the machine's name or host name (or the host name's first label), and only one guest and one machine share it. When a machine's name fits two or more guests, Farranest links it to none of them and says so in *Settings → Proxmox VE* and above the guest list; rename one of the guests to fix it.

The machine's own monitor then depends on the guest's, the node's and the API's. If the VM stops, the node goes offline or Proxmox stops answering, you get one notice about that, not a second one about the machine that stopped reporting. If the VM is stopped on purpose, the machine inside is off as well. Parents you add to the machine's monitor by hand stay; Farranest only adds and removes the ones it set.

## Network and airgap mode

The requests go through Farranest's outgoing connection gate and appear in *Settings → Outgoing connections*, with the time of the last contact. They follow `HTTPS_PROXY` and `NO_PROXY` like any other.

A Proxmox at home (a private address, or a name such as `.home.arpa`, `.lan` or `.internal`) is not cut by airgap mode. A Proxmox on a public address is: while airgap mode is on, the connection shows that it is blocked and its monitors stay unknown.

## Turning it off

Switching the connection off archives its monitors, with their history; switching it on again brings them back. The guests' settings (stopped now and then) are kept.
