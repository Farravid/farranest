---
name: false-alarm
description: The app works but its monitor fails, or its notices are wrong, repeated or missing (archived or paused monitor).
---

The app is right and the check is wrong: fix the check, leave the app running.

1. Prove that the app works: get_monitor for what it checks and the exact error; container_logs for requests being answered; list_containers for a healthy state. Done when you have one sign of the app working that does not come from the monitor. Without it, read the skill app-down.
2. Match the evidence:

| Evidence | Fix, with edit_monitor |
|---|---|
| 401 or 403: the app asks to sign in | Add the code to `expectedStatus`, as in "200-299,401" |
| A redirect to a sign-in page, or the page of a sign-in proxy | `allowLoginPage` true |
| 404 or another code on an address that moved | `target` with the address the app uses now, seen in its log, ports or proxy route |
| The port or name changed after a move | `target` |
| The expected text is no longer on the page | `keyword` with text the page has |
| Its own self-signed certificate at home | `ignoreTls` true |
| Fails for one check now and then, answers slowly | `retries` or `timeout`, a little higher |
| Reachable from its machine and not from Farranest | `checkFrom` with that machine |

3. A monitor that seems missing is archived or paused: list_monitors with its `state` finds it, and set_monitor_state brings it back with "recover" (archived) or "resume" (paused). Its history comes back with it, so recover it instead of creating another. An app that was taken as ignored comes back with stop_ignoring.
4. A machine or guest that is off now and then is not failing: it is marked as such in Infrastructure → Machines. Planned work gets open_maintenance.
5. Check with check_monitor. Done when it passes for the right reason: the new setting must still fail if the app goes down.

Where you have no edit_monitor, write the field and the exact value it needs.
