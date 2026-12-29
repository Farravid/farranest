---
title: The agents
description: What each AI agent does, when it runs, how much it reasons, and how to keep it away from something.
---

Besides the assistant, five agents call the model at fixed moments. Each has editable criteria (the instructions it follows, with versions you can roll back), an optional monthly token budget for paid models, and a log of every call. They are under *Automation → Pilot*, where the *What it does on its own* column says what each one settles without asking you, and under which policy.

| Agent | When it runs | What it may do |
|---|---|---|
| **Updates agent** | Before and after an update, a day later, and after a failure | Judge the risk and decide on its own whether to wait before an update (it holds the version for you) and whether an update broke after it (which rolls it back). A fix after a failure is only proposed. |
| **Inventory agent** | When there are unnamed services or devices: on each autopilot round or once a day, and when you start a round | Suggest names, icons and groups. The autopilot applies them according to its policy for those actions (automatic, ask or never). |
| **Watchdog** | When an alert opens | Read the incident, what the [`diagnose`](../mcp/#mcp-server) tool finds about it, logs and metrics, and ask for one action: a restart, a remedy task, starting a Proxmox guest, going back from an update, correcting a monitor, changing the app's configuration or, when none of those fixes it, a command. Whether each one runs alone is the autopilot's policy, which starts at *ask*, except a change of configuration and a command, which always wait for you and are shown whole. See [What the watchdog can do](../ai-watchdog/#what-the-watchdog-can-do). |
| **Diagrams agent** | When the homelab's facts have changed: once a day (06:00) or as soon as they are stable. Also once a week, and on *Regenerate now* | Improve the homelab map's diagrams. Farranest keeps them only if archify validates them and every app is visible. See [Homelab map](../homelab-map/). |
| **House review** | Once a day (02:00), and on *Review now* | Look over the whole homelab for what is not a failure yet, decide what deserves your time, and ask for the same restarts, remedies, configuration changes and commands as the watchdog, under the same policies. See [The house review](../ai-house-review/). |

The watchdog reads the [skills](../ai-skills/#skills), the [notes](../ai-skills/#memory) and the documentation too. The agents read with their own narrow permissions and never delete anything. A remedy task is a task of the incident's machine whose name starts with `remedy-`, with a manual trigger, enabled and applied. Its script runs as root, and if the watchdog's autopilot policy is *automatic* it runs without asking: give that name only to narrow fixes that are safe to repeat. With AI off, or over budget with no model at home, Farranest's own rules decide instead.

An agent reads for as long as it finds something new and its time allows. If its answer is not in the shape Farranest needs, Farranest tells it what is wrong and asks once more. A map diagram whose only fault is a bracket too many or too few is mended without asking. If the model's server is down, runs out of time or still gives no usable answer, the call fails with that reason in the log and Farranest's rules decide.

## When an agent works and how much it reasons

Both are settings of each agent's page (*Automation → Pilot*, then the agent). They apply from its next call, without a restart, and are not part of its versions: going back to an earlier version leaves them as they are.

**When it works.** The diagrams, inventory and house review agents can wait, so you can choose between *Right away* and *Once a day* at a time of day. The diagrams agent comes set to once a day at 06:00, the house review to once a day at 02:00, and the inventory agent to right away. The house review has *Only when I ask* instead of *Right away*. The other agents answer something that has just happened (an alert, an update, your message), so they always work right away.

Once a day means:

- What comes up during the day waits and goes out in one pass. If there is nothing to do, the model is not called.
- The time is in the time zone of *Settings → General*, also when the clocks change. If that is left at UTC, the server's own time zone counts.
- If Farranest was off at that time, the pass goes out when it is back on, once, that same day.
- If the model does not answer, Farranest tries again the same day. It waits longer the longer the failed try took, up to 6 hours. An answer that Farranest could not use counts as the day's pass.
- What you ask for goes right away: *Regenerate now* on the map, *Review now* on the house review, or a round of the autopilot.

The page says when the next pass is due.

**How much it reasons.** *The server decides*, *A little* or *A lot*. The house review comes set to *A lot*, and you can change it to any of the three. *A lot* suits an agent that works at night: it gets 16,000 tokens to reason instead of 4,000, and at least 6 more minutes for each call. A server that does not support this option is asked again without it. Claude Code decides on its own, so there the setting has no effect.

An API key that changes either setting waits for your approval, like any other change to an agent.

## Update assistant

- **Ask the AI** on an update opens the chat with a question about its risk. The model reads the release notes.
- When an update **fails and is reverted**, **Propose a fix** asks the model for a change to the compose file or `.env` in your repository. Secret values are masked before they go out: every value in an `.env` file, and in the compose file the variables whose name looks secret, passwords in URLs and the value after a flag like `--db-pass` or `-u`, also when they sit further inside a line, as in `environment: [DB_PASSWORD=x]` or a health check. A secret written any other way is not recognised, so keep secrets in `.env` files. The model can only add new variables, not change ones it has not seen. When the compose file is in a repository, the fix is opened as a **pull request**, which you merge. When the compose file lives on the host, the fix waits for you to apply it from the update page; an API key that asks to apply it gets a pending approval that shows the diff. Farranest never applies a fix from the model on its own, even one that only adds environment variables, because a variable such as `DOCKER_MODS` or `LD_PRELOAD` can run code in the container. After you merge or apply it, Farranest deploys, verifies and reverts if needed, like any update.

## The hourly limit

The autopilot does at most 10 things an hour on its own, over all its actions together: what its rules do, automatic updates, and what the watchdog and the house review ask for. It counts the last 60 minutes, not the hour on the clock, and an action that failed or was undone counts too. What you approve, what you do yourself and what an API key does are not limited by it, and do not count.

At the limit:

- An action of the watchdog or the house review waits for you as an approval, because the agent does not ask twice.
- The rest, such as an automatic update, is left for later: Farranest tries again when there is room. It does not become an approval.
- You get the notice **The pilot reached its limit**, once an hour at most.

Deleting what the autopilot archived more than 30 days ago has its own limit, also 10 an hour, so that a long list does not use up the actions an alert needs.

[`get_pilot`](../mcp-tools/) and `GET /api/v1/pilot` say the limit (`maxPerHour`) and how much is used (`usedThisHour`). You can set it from 1 to 100. An administrator changes it in *Automation → Pilot*, under *Hourly limit, ntfy summary and AI for the rules*, which also shows how much is used; or with `PUT /api/v1/pilot` and `{"maxPerHour": 20}` in their own signed-in session. An API key cannot, whatever its permissions.

## Hands off

Mark a service, a container, a machine or a monitor as **Hands off** and nothing changes it without asking you. The button is on its page; for a service it is in *Edit*, and for a monitor in the menu of its page. Only an administrator sets or removes the mark.

- The autopilot, the watchdog, remedy tasks and automatic updates leave it alone. What they would have done waits for you as a proposal, unless you set that action to *never*.
- In the chat, every change of it is a card, also those that are normally done at once. Through [MCP](../mcp/) or the API, a key gets a pending approval.
- It covers what the resource runs on. If you mark a container, restarting its machine asks you too, and so does restarting the container whose network it uses. Marking a machine covers its containers.
- Units, tasks, jobs and backup repositories count as their whole machine.
- Reading, checking and notices go on as usual, and so does what you do yourself in Farranest.
- A task you scheduled goes on running: Farranest does not know what its script touches.
- The mark of a container goes by its machine and its name. If you rename the container outside Farranest, or enroll its machine again, the mark no longer has any effect: set it again.
- If you set the mark while an update is running and the update fails, Farranest still finishes its automatic rollback.
