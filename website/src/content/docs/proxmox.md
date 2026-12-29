---
title: Proxmox VE
description: Watch the nodes, VMs and containers of a Proxmox VE cluster through its API, with a read-only token, without installing anything in the guests.
---

Farranest can read a Proxmox VE cluster through its API: every node, VM and LXC container, with its state, CPU, memory, disk, uptime and tags, and the storage the cluster reports. Nothing is installed inside the guests, and the API token only needs to read. If you want, it can also [start a stopped guest](#let-farranest-start-guests).

The guests appear in *Infrastructure → Machines*, under the machines that run a Farranest agent, grouped by node; guests whose node is not in the read are grouped under *Unknown node*. Each node and each guest gets a monitor that follows the same alert rules as any other check.

## Create a read-only token

Farranest needs an API token with the **PVEAuditor** role, the built-in role that can see everything and change nothing. Run this on any node, as root:

```sh
pveum user add farranest@pve
pveum aclmod / -user farranest@pve -role PVEAuditor
pveum user token add farranest@pve monitor --privsep 1
pveum aclmod / -token 'farranest@pve!monitor' -role PVEAuditor
```

The third command prints the token's secret, a UUID, once. Copy it.

With `--privsep 1` the token has only the permissions you give it, and never more than its user has: Proxmox applies those that both hold, so the user needs the role too. You can also do the same in the web interface, under *Datacenter → Permissions*.

Farranest reads the token's permissions (`GET /access/permissions`) when it connects, whenever the address, token ID or secret changes, and every 10 minutes. If the token holds any privilege that is not an `.Audit` one, such as `VM.Allocate` or `Datastore.Allocate`, Farranest refuses to use it: the connection shows the privileges it found and reads nothing until you give it a token without them. The only exception is `VM.PowerMgmt`, described [below](#let-farranest-start-guests). A token from `root@pam` without privilege separation is refused for the same reason.

Proxmox leaves out the guests the token may not see, and without `Sys.Audit` it lists the nodes without their CPU, memory and uptime. Farranest needs `VM.Audit` on `/vms` and `Sys.Audit` on `/nodes`, both with propagate; the PVEAuditor role on `/` gives both. In Proxmox a permission on `/vms` or `/nodes` replaces the one inherited from `/`, so a token with PVEAuditor on `/` and NoAccess on `/vms` sees no guests. When one of the two is missing, from the token or from the user it belongs to, the connection says so and names the privilege. Farranest still checks what it sees, but it does not forget anything for being out of the token's sight.

You can hide a single guest from Farranest with NoAccess on it (`/vms/100`) or on its pool. The connection does not show it as a problem: a guest that already had a monitor keeps it, with its history, and its state is unknown.

## Let Farranest start guests

This is optional. With `VM.PowerMgmt`, Farranest can start a guest that must always run and is stopped: from MCP (`start_guest`), or on its own when the [watchdog](../ai-watchdog/#what-the-watchdog-can-do) diagnoses the alert and its policy allows it. Create a role with that privilege and give it to the user and the token, next to PVEAuditor:

```sh
pveum role add FarranestStart --privs VM.PowerMgmt
for role in PVEAuditor FarranestStart; do
  pveum aclmod /vms -user farranest@pve -role $role
  pveum aclmod /vms -token 'farranest@pve!monitor' -role $role
done
```

PVEAuditor is repeated because a permission on `/vms` replaces the one inherited from `/`. To allow it only on some guests, use their path (`/vms/101`) instead of `/vms`.

Proxmox has no privilege only for starting: anyone who gets hold of this token could also stop those guests. Farranest itself only starts them, and refuses a guest that is locked, that you marked as stopped now and then, or whose node is offline.

## Connect

In *Settings → Proxmox VE*:

- **Address**: the API of any node, such as `https://pve.home.arpa:8006`. Only `https://` is accepted, so the token never travels in clear.
- **Token ID**: `user@realm!name`, for example `farranest@pve!monitor`.
- **Secret**: the token's UUID. It is stored encrypted with `FARRANEST_SECRET_KEY` and never sent back to the browser or the API. Leave it blank to keep the saved one. If you change the address to another server, or the token ID, Farranest asks for the secret again.
- **Certificate**: Proxmox uses a self-signed certificate unless you set up your own, so Farranest needs to know which one to trust. Paste either its **fingerprint** (SHA-256, shown in the node's *System → Certificates*, or with `pvenode cert info` on the node) or the **CA** that signed it, in PEM. With a fingerprint, Farranest accepts exactly that certificate and no other, whatever name it carries. With neither, the system's trusted authorities are used, which only works with a certificate from a public CA.

**Test** tries the connection without saving it and says how many nodes and guests it sees, or what went wrong. With a token that can do more than Farranest accepts it stops after reading the permissions, and lists the privileges to remove; with one that cannot see the whole cluster it says which privilege is missing. When the certificate is not trusted, the message includes the fingerprint the server presented; compare it with the one Proxmox shows before you paste it.

*Read Proxmox VE* is on for the first connection, so saving it starts the reading. While it is off, Farranest keeps the connection and reads nothing, and the page says so.

## What Farranest reads

Every 30 seconds Farranest makes one request, `GET /cluster/resources`, which returns every node, guest and storage of the cluster at once. It does not ask each guest for its state, so a cluster with a hundred guests costs the same request as one with three. The token's permissions and the Proxmox version are read every 10 minutes. Before it forgets a guest that is gone, Farranest also asks Proxmox whether the token may see that guest.

When some machine runs a Farranest agent, Farranest also reads the configuration of each guest, to find which one the machine runs in: once when it first sees the guest, and again every 10 minutes, five guests at most in each read. A configuration that cannot be read, because the node does not answer within 3 seconds or Proxmox returns an error, is asked for again a minute later, and what Farranest knew about that guest stays as it was. From the configuration it uses only the MAC addresses of the network cards. Proxmox asks for `VM.Audit` on the guest, which the PVEAuditor role includes.

- **Nodes**: online or offline, CPU, memory and uptime.
- **VMs and containers**: running or stopped, CPU (as a share of the guest's own cores), memory, disk, uptime and tags. Templates are left out. Proxmox does not report the disk use of a VM without its guest agent, so a VM usually shows only its disk size.
- **Storage**: used and total space of each storage on each node, including Proxmox Backup Server storages.

Farranest does not read the backups stored in Proxmox Backup Server through Proxmox VE: that would take one request per storage and node on every read. The `vzdump` and PBS jobs are already covered by the agent; see [Backups with restic](../backups/).

## Monitors and alerts

Farranest creates one system monitor for the API itself, one per node and one per guest, and keeps them in step with the cluster: a guest that moves to another node, or is renamed, keeps its monitor. They nest, so that a dead host sends one notice instead of one per guest:

- The **API** monitor fails when Proxmox does not answer, refuses the token or the token can do more than Farranest accepts, and is degraded when the token cannot see the whole cluster.
- A **node** depends on the API, and fails when Proxmox reports it offline.
- A **guest** depends on its node. It fails when it is stopped and must always run. A guest on an offline node, or one Proxmox holds with a lock (a stop-mode backup, a migration, a snapshot), is not counted as down.

Parents you add to one of these monitors by hand stay; Farranest only adds and removes the ones it set.

Confirmation, notices, severity, maintenance windows, acknowledging and silencing work as for every other monitor: a stopped guest is down, and its notice is critical. See [Notifications](../notifications/).

### Guests that are stopped on purpose

Some guests are switched off most of the time: a Windows VM for games, a test machine. Mark them **Stopped now and then** from the guest's menu in *Infrastructure → Machines*. For a guest that runs a Farranest agent, the menu opens from the guest badge on the machine's row. Stopped is then off, not down: no incident, no notice, and the time off does not count against availability. When the guest starts again it is checked as usual.

A guest that is already stopped the first time Farranest sees it is marked that way; change it if it should always run.

A guest that runs a Farranest agent follows its machine: if you marked the machine as *Sometimes off*, the guest is stopped now and then too, and its menu says where that comes from. The audit log records when a guest starts to follow a machine. This needs the machine to report the [MAC address](#guests-that-also-run-an-agent) of the guest; sharing a name is not enough. Every copy with that MAC address follows the machine, not only the one it is linked to, so starting a copy gives no notice about the original you stopped. If another machine that must always run reports the same address, the guest follows neither. Choosing something in the guest's menu, such as *Must always run*, takes precedence over the machine from then on.

A machine can also be *Sometimes off* without anyone having chosen it: its agent decides from `power` in `agent.yml` or, by default, from the kind of computer. The guest does not follow that, because an agent would then be able to silence the notices about a guest on its own. The guest's menu says so. To make it follow, open the machine's page and choose *Sometimes off*, even if it is already selected, or mark the guest itself.

If you delete one of these monitors, Farranest does not create it again while the guest exists.

A guest or node that is missing from a read is unknown, not down. If it is still missing after three reads in a row and at least 10 minutes, Farranest forgets it: it deletes its monitor, with its history, without an alert. A guest the token may not see is not forgotten, nor is one Proxmox does not answer about: Farranest writes that in its log and asks again 10 minutes later. A node that some guest still names is not forgotten either, even if the read does not list the node. A read with no nodes, where there were some, forgets nothing, however long it lasts. A read with nodes and no guests, from a token that can see the whole cluster, means the guests were deleted: they are forgotten as usual. Farranest keeps a forgotten guest's settings: if it comes back, it is still stopped now and then, and a monitor you deleted stays deleted, also one you deleted while the guest was missing.

Proxmox reuses VMIDs, so a new guest under the VMID of a deleted one must not inherit the old guest's settings. Proxmox VE 9.3 and later report when each guest was registered: a new registration under a known VMID starts clean at once, with a new monitor. With older versions, Farranest goes by the name, but only when the old guest had been forgotten or the API's address changed (it may be another cluster); otherwise a guest that changes name is the same one, renamed.

## Guests that also run an agent

If a VM or container runs a Farranest agent, it is shown once, as a machine, with a badge that says which guest and node it is. Farranest links them by MAC address: the agent reports the ones of the machine's network interfaces, and Proxmox the ones of the guest's network cards. The names do not have to match.

The name is the fallback, for when the MAC addresses cannot tell: the token may not read the guest's configuration, the agent reports no MAC address, or it reports only one made up inside the machine, as some bridges have. The guest's name must then be the machine's name or host name (or the host name's first label). A machine and a guest of the same name with different network cards are not linked. While a guest's configuration has not been read yet, or its node does not answer, a link that already existed is kept, and a name does not replace it.

Since version 8.1, Proxmox VE gives new network cards an address that starts with `BC:24:11`. Earlier versions gave random ones of the locally administered kind, the same kind bridges make up, and a guest keeps the address it was created with. Those link by MAC address like any other. The difference is only in the fallback: a machine that reports nothing but addresses of that kind can still be linked by its name to a guest with other cards.

When Farranest cannot tell which guest a machine runs in, it does not link it, and says why in *Settings → Proxmox VE* and above the guest list:

- **Several guests with the same MAC address**: a guest was copied or restored with the address of the original. Farranest picks the only one that is running; if all are stopped, the one the machine was last linked to; and otherwise the only one with the machine's name. If that does not settle it, generate a new MAC address for the copy in Proxmox, under *Hardware → Network Device* (*Network* in a container); two running guests with the same address also get in each other's way on the network. Clones made in Proxmox get a new address by themselves. The change shows within about 10 minutes. Renaming the copy also works, if only one guest is then left with the machine's name.
- **Several guests with the same name**, when the MAC addresses cannot tell: rename one of them.
- **Several machines with the same MAC address**: two agents report the address of one guest. If one of them reported it while the other was on, or had been off for less than 10 minutes, the guest is linked to the one that had it first; otherwise the names decide, and if they do not say which one it is, there is no link. In the first case the notice also appears with the link made, because the guest does not follow a machine that is *Sometimes off* while another one with its address must always run. If one is an old entry of the same machine, remove it from Farranest; if they are two machines, give one of them another address.
- **Same name, different network cards**: the machine and the guest share only the name. If they are two different ones, rename one; if they are the same, the machine must report the address Proxmox shows for the guest's network device.

The machine's own monitor then depends on the guest's, the node's and the API's. If the VM stops, the node goes offline or Proxmox stops answering, you get one notice about that, not a second one about the machine that stopped reporting. If the VM is stopped on purpose, the machine inside is off as well. Parents you add to the machine's monitor by hand stay, even one that Farranest would also add; Farranest only takes away the ones it set.

## Network and airgap mode

The requests go through Farranest's outgoing connection gate and appear in *Settings → Outgoing connections*, with the time of the last contact. They follow `HTTPS_PROXY` and `NO_PROXY` like any other.

A Proxmox at home (a private address, or a name such as `.home.arpa`, `.lan` or `.internal`) is not cut by airgap mode. A Proxmox on a public address is: while airgap mode is on, the connection shows that it is blocked and its monitors stay unknown.

## Turning it off

Switching the connection off archives its monitors, with their history; switching it on again brings them back. The guests' settings (stopped now and then) are kept.
