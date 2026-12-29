---
title: The house review
description: A nightly look over the whole homelab for problems that are not an alert yet.
---

*Automation → House review* shows what is not an alert yet. Once a model is chosen for its agent, Farranest reviews the whole house every night at 02:00. Without a model it does not run. *Review now* starts one at once.

Farranest gathers the facts first, without the model. It looks for:

- disks that will be full within two weeks if they keep growing as they do (one night when a lot was written is not growth);
- backups that nobody has restored, or that save much less than before;
- certificates that are about to expire and should have been renewed;
- containers that restart by themselves, or use nearly all the memory they may;
- errors that are new in the logs of the containers and the machines;
- connections to something that is gone, monitors that watch nothing, and machines without a backup or a monitor.

The agent then reads what is odd, looks further with read-only tools, and decides what deserves a notice, why, and what to do. A large homelab goes to the model in parts, and if one part fails the others go on. What an answer leaves out is asked once more. What the model still did not judge is shown as Farranest read it, and you are told. The agent can also report something else it read in a container's log, but only with the exact line: Farranest looks for that line again, and discards the finding if it is not there.

You get one notice, and only when there is something new. What you were already told stays on the page without another notice, unless it gets more serious. *I know* keeps a finding on the page and out of the notices for as long as it lasts. *Set aside* lists what the agent thought was not worth a notice, with its reason. Two different errors of the same container are two findings, so knowing about one does not hide the other. A log shows at most three that you have not marked as known, and says how many more there are.

Some healthchecks get an HTTP error on purpose, for example a 406 from an app that does not accept a plain request. Farranest does not count those lines when the container is healthy, its last checks passed, and each of them left a 4xx line in the log for the address the healthcheck asks for, from the container itself. A 5xx, a 4xx to someone else, or a line that does not say who asked still counts.

A finding ends only when a review has checked that it is gone. For each thing it looks at, a review answers that the problem is there, that it is gone, or that it could not tell and why. Everything it could not tell is listed under *Could not be read* and given to the agent, and the page does not say *Nothing to look at* while that list has something. Some examples:

- A machine that is off, or an agent with log reading turned off. While any machine is off, Farranest also can't tell whether a proxy route leads nowhere, because the app may be on that machine.
- A disk with less than four days of history, or a log too long to look through whole.
- Whether the name in a variable such as `DB_HOST` exists, when the agent of that machine is from an earlier version: it does not send the names in `extra_hosts`. Reinstall it.
- Whether a machine has a backup, when the answer depends on Proxmox and Proxmox does not answer.

Farranest only follows variables that are surely the address of a connection, such as `DB_HOST` or `REDIS_URL`. A proxy route is a finding when it leads to a container name that does not exist. An address Farranest does not know may be of something it does not watch, so the map says so and the review leaves it out. Of the backup tools, only restic says how much each copy read, so only its jobs are checked for shrinking.

The line of a log, and the agent's words about it, need the *logs* permission. Without it, the finding is shown and says that the permission is missing.

What already has an open alert is left to the watchdog, and is listed as not reviewed. The [monthly report](../notifications/#monthly-report) counts what happened, and does not repeat these findings.

An action goes through the autopilot, with the limits and the brake the watchdog has. There is no alert to close here, so when the app has a monitor Farranest checks that it still answers, and the next review says whether the finding is gone. The agent never acts on Farranest's own containers, on those whose network they use, or on the Docker they run in: it tells you instead.
