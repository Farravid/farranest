---
name: network-dns
description: Names that don't resolve, timeouts, no route, or several apps or machines unreachable at once.
---

Find how far the traffic gets. What fails at the same time tells more than each error.

1. Scope it: diagnose with one of the incidents gives what else failed at the same time, what changed just before and what it depends on; list_incidents, everything that is failing now. Done when you can say which of these it is: one app, one machine, one network, or everything.
   If you have the tools that read inside a machine, check_from_machine tries the same address, port or name from another machine (dns with dnsServer asks one DNS server): what answers from one and not from the other says where it is cut. Checking a name may wait for a person's yes.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| "no such host" for a container's name | That container is stopped, or not on the same Docker network | Start it; if it runs, the networks in the compose file |
| "no such host" for public names, from everywhere | The DNS server of the house | Restart it; until it answers, everything that uses names fails |
| Names fail on one machine only | That machine's resolver | Its DNS setting, on the machine |
| By IP it works, by name it does not | A DNS record is missing or old | Fix it in the DNS server |
| "connection refused" | The host answers, nothing listens on that port and address | listening_ports shows whether the app listens on another port, or only on 127.0.0.1; if it does not listen at all, read the skill app-down |
| "i/o timeout", "no route to host" | Firewall, or the machine is off | get_machine: is it on and reporting? |
| Only the apps behind one VPN container fail | The VPN container | Restart that container: its dependants go with it |
| Only outside addresses fail | The internet connection | Nothing to restart at home; say since when |

3. get_homelab_node on the failing node gives what it depends on. Act on the thing the others share, with run_runbook "restart" for a container or restart_unit for a service such as the DNS server.
4. Check with check_monitor on two of the affected monitors, one of them on another machine if there is one. Done when both answer.

Routers, firewalls and DNS records are changed in their own program: say which one, the record or rule, and its value.
