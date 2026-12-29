---
title: Local AI
description: Which local model has been tested and with what result, how to test yours, what each agent does alone, what asks you first and how to undo it.
---

Farranest's agents are built to work with a model that runs at home. The model reads the problem and chooses what to do. Farranest decides whether that is allowed, does it, and checks the result itself.

With a model at home, your logs, names and settings are not sent to a hosted model. [Outside tools](../ai-outside-tools/) are the exception: if you add one, its server receives the queries.

## Set it up

1. Run a server that speaks the OpenAI chat API, such as Ollama, llama.cpp or vLLM, with a model that supports tool calling. With Ollama, raise `num_ctx` to 8192 or more.
2. In *Settings → AI*, add an **OpenAI-compatible** connection with its address, for example `http://ollama:11434/v1`, and the name of the model.
3. Press **Test**. It says whether the model answers and whether it can call tools.

Every agent uses the default connection unless you choose another on its page. See [Connect a model](../ai-connections/) for the details.

## Which models have been tested

One local model has published results: `qwen4-35b`. Its quantization and hardware were not published, so expect other numbers on yours. There are no published results for any other model.

| Test, 24 December 2026 | Result | Source |
|---|---|---|
| Assistant, 15 questions asked 3 times | 45 of 45 | [#95](https://github.com/Farravid/farranest/pull/95) |
| Watchdog, 10 incidents given 3 times | 30 of 30 | [#102](https://github.com/Farravid/farranest/pull/102) |
| Real faults in a test homelab, watchdog cases only | 24 of 27 | [#102](https://github.com/Farravid/farranest/pull/102) |
| Real faults in a test homelab, all cases | 39 of 57 | [#102](https://github.com/Farravid/farranest/pull/102) |

How to read them:

- These cases were also used to adjust Farranest's instructions and tools, so a problem nobody has tried can go worse.
- The *all cases* figure is from an earlier version of that change and was not measured again at the end.
- In the first run on real faults, one attempt did damage. In the later runs, none did.
- A full disk volume still fails, because no agent can delete files.
- The test homelab has no Proxmox and applies no updates.

The model is not retrained. What was adjusted is Farranest: the instructions, the tools and the checks.

## Test your model

The tests are a command for a terminal. The app has no button for them: **Test** in *Settings → AI* only makes one short call.

You need Git, [Go](https://go.dev/dl/) 1.27 and a server that answers `GET /models`, as Ollama, llama.cpp and vLLM do. From a copy of the repository:

```sh
git clone -b main https://github.com/Farravid/farranest.git
cd farranest
FARRANEST_EVAL_URL=http://ollama:11434/v1 FARRANEST_EVAL_MODEL=qwen3 FARRANEST_EVAL_MIN=90 \
  go test -count=1 -timeout 0 -v -run '^TestExamChat$' ./internal/chat/
```

Change the address and the model for yours. The homelab in the questions is invented: nothing real is read or changed. The model gets each question three times, one request at a time, so a slow machine can need a long while.

At the end it prints the report. Look at the `TOTAL` line, then at the lines with ✗, which say what went wrong in each case. `FARRANEST_EVAL_MIN` is the lowest percentage you accept. **Without it, Go prints `PASS` whatever the score is.**

The other agents have their own exam. Change the end of the command:

- Watchdog: `-run '^TestExamWatchdog$' ./internal/vigilante/`
- Risk of an update: `-run '^TestExamRisk$' ./internal/ai/`
- Updates agent, before, after, a day later and the fix: `-run '^TestExam(Before|After|Day|Fix)$' ./internal/updates/`
- System packages of a machine: `-run '^TestExamSystem' ./internal/fleet/`
- Inventory: `-run '^TestExamInventory$' ./internal/pilot/`

`FARRANEST_EVAL_KEY` sets a key if your server needs one.

Start with the assistant and the watchdog. If yours scores low, leave the actions on *Proposes* and read what it proposes for a while before you make any of them automatic.

## What each agent does alone

On a new install the autopilot is paused and every action is on *Proposes*, so the watchdog, the house review and the inventory agent only propose. To let them act, turn the autopilot on and set the actions you choose to *Automatic* in *Automation → Pilot*.

| Agent | Without asking | Asks you |
|---|---|---|
| [Assistant](../ai-assistant/) | Reads. Makes changes that are easy to put right, such as a restart, on what you are asking about | Everything else, with a card that shows the change |
| [Watchdog](../ai-watchdog/) | Looks for the cause. Restarts, runs a remedy task, starts a Proxmox guest, goes back from an update or corrects a monitor, for each of those you set to *Automatic* | Those on *Proposes*. Always: a change of an app's configuration, and a command |
| [House review](../ai-house-review/) | Reviews and notifies. Restarts and remedies, if *Automatic* | Those on *Proposes*. Always: a change of an app's configuration, and a command |
| [Updates agent](../ai-agents/) | Holds a version before it is applied. Declares that an update broke the app, which starts the rollback | The fix for a failed update, which is only a proposal |
| [Inventory agent](../ai-agents/) | Suggests names, icons and groups, and the autopilot applies them if *Automatic* | Those on *Proposes* |
| [Diagrams agent](../homelab-map/) | Changes the diagrams of the homelab map, and nothing in your homelab | Nothing |

The updates agent makes its two decisions whatever the autopilot's settings say.

## The limits you set

- **Per action:** *Automatic*, *Proposes* or *Never*, in *Automation → Pilot*. A change of an app's configuration and a command ask even on *Automatic*.
- **Per hour:** 10 automatic actions. After that, an agent's action waits for you. See [The hourly limit](../ai-agents/#the-hourly-limit).
- **Per thing:** mark a service, a container, a machine or a monitor as [Hands off](../ai-agents/#hands-off) and every change of it asks. The container label `farranest.pilot=off` keeps the autopilot away from that container.
- **All at once:** pause the autopilot. With [`FARRANEST_READ_ONLY`](../configuration/#read-only-mode) Farranest applies no updates and takes no action on an incident.

When something waits for you, the notice on your phone opens it. You sign in and approve or reject there, so the phone must reach Farranest, for example over your VPN.

## When a fix does not work, and how to undo

After the watchdog acts, the monitor of the incident must pass three checks in a row, over at least two minutes. Farranest makes that check, not the model. If it fails, Farranest undoes what can be undone and the watchdog may try one different action: two attempts at most per incident. After three automatic actions in a row that fix nothing, it stops acting and only proposes.

| What was done | How it goes back |
|---|---|
| Accepted a service, set its icon or group, named a device, changed a threshold, corrected or archived a monitor | **Undo** in *Automation → Pilot* |
| Changed an app's configuration | Farranest puts the file back if the app does not work with it. Later, **Undo** in *Activity* |
| Updated an app through its compose file | If the update fails, the earlier version returns with the [copy of its data](../configuration/#the-data-copy-before-an-update), when there is one |
| Restarted a container or unit, started a guest | It has no **Undo** |
| Ran a command | It cannot be undone, so it always asks |

*Activity* lists every change with who made it. An administrator can undo from there, or ask the assistant to do it.
