---
name: proxy
description: An address that fails through the reverse proxy (502, 503, 504), a wrong page or an expired certificate.
---

The proxy answers for the app, so its error code says which side is wrong.

1. Compare both sides: diagnose with the monitor of the public address gives its error, the certificate, and the app with its log; get_homelab_node, the route and the container behind it; container_logs of the proxy filtered by the host name. Done when you know whether the app answers without the proxy.
2. Match the evidence:

| Evidence | Cause | Fix |
|---|---|---|
| 502 on one address, its container stopped | The app | Read the skill app-down |
| 502 on one address, its container running and answering | The route points to an old port, name or network | Correct the upstream in the proxy: list_containers and listening_ports have the port the app publishes, read_app_file of the proxy what the route says now |
| 503 | The proxy has no healthy backend for that host | The app's state, then the route's labels or entry |
| 504 | The app takes the request and does not finish | The app is hung: restart the app |
| 404 from the proxy itself | No route matches that name | Add or correct the host name in the proxy |
| Every address fails at once | The proxy, its machine or the DNS | Restart the proxy; if it does not start, its log names the wrong line |
| Certificate expired or for another name | Renewal failed | The proxy's log for that domain: DNS challenge, port 80 closed, or a rate limit. Restarting again and again uses up the limit |

3. Restart with run_runbook "restart" only what the table names. Routes and certificates are configured in the proxy's own files or panel, on its machine: give the host name, the upstream and the port that should be there.
4. Check with check_monitor on the public address. Done when it answers, and another address behind the same proxy still does.
