---
title: The assistant
description: Ask about your homelab in a chat, let it make changes, and see which ones ask you first.
---

The assistant opens from its button in the top bar, or from the command palette (`Ctrl K` or `/`): choose *Open the assistant*, or type a question and choose *Ask the AI*. Ask it about your homelab: how is everything, why is this service failing, what is the risk of updating that one.

## Ask and follow an answer

- It uses the same tools as the [MCP server](../mcp/), with **your** permissions. If your user can only read, the chat can only look.
- Reading is done without asking.
- The answer goes on in Farranest, not in the page. Close the panel, the browser or the laptop: when you open the assistant again, on any device where you are signed in, you see what it has done and the rest as it happens. Signing out ends what it may do: the next thing it tries fails, and the pages of that session stop receiving the answer.
- While it works, a line above the text box says what it is doing and for how long. **Stop** cuts the answer, also while the model is thinking. A change that has already begun is finished, and the conversation shows how it went.
- You can write while it works. It reads your message before its next step, so you can correct it or add something without starting again. No change begins while a message of yours is still unread. If it was about to ask you to confirm something, that card is cancelled.
- If Farranest restarts in the middle, the answer stays as interrupted and nothing is repeated. A change that was under way is marked as *Not known whether it was done*, and the card says what to look at and takes you there. Press **Continue** to let the assistant carry on; from there it asks you before every change. Whether you press it or write something else, repeating a change that may have been done always needs your confirmation in that conversation, and the card says that it is not known whether the earlier one was done. The same goes for a change that was sent to a machine and got no answer, because it took too long or the connection was lost.
- When you are not looking, a [notice](../notifications/) tells you that an answer of a minute or more has ended, or that it waits for you to confirm something.
- It keeps looking for as long as it finds something new, without a fixed number of steps. When it repeats itself, or its time is running out (15 minutes for one message), it stops and answers with what it has. On a connection that costs money, it also does so when one message has used 500,000 tokens, some 20 steps, counting what it used before a card. If the provider does not report tokens, Farranest estimates them from the length of the text.
- If the model only writes an action in its answer instead of asking for it, it is told to ask for it, and you get a card. If it still does not, the chat tells you that what it wrote was not run.
- It answers in the language of your last message.
- Conversations are stored in your Farranest, and each person sees only their own. Farranest keeps the latest 200 of each person.
- The clock button at the top of the panel lists your conversations, the latest first. Choose one to read it and go on writing in it. An answer under way in another conversation continues, and the list shows which ones are still being answered or wait for you to confirm something. What you have written and not sent stays with its conversation until you reload the page.
- The bin next to a conversation deletes it, after asking you. If it was being answered, the answer is cut. A change that has already begun is finished, and the audit log keeps it. Deleting a conversation undoes nothing.
- Temperature is 0 for tool use and the agent loop, so decisions repeat.

## What it changes and what asks first

- Changes that are easy to put right are done at once, and the conversation shows what was done: start or restart a container or a unit, open or close a maintenance window, go back from the last update of a container, reread a backup repository, prepare a fix for you to decide on, create, edit, pause, archive or recover a monitor or a service, accept or dismiss a discovered one, stop ignoring something you removed, change the thresholds of a machine, mark a machine or a Proxmox guest as always on or not, acknowledge or silence an incident, and change the memory, CPU, restart or healthcheck times of an app in its compose file, within [some ranges](#what-an-agent-changes-in-a-compose-file-by-itself). When the change can be undone and you are an administrator, it has an **Undo** button. A restart has none.
- Everything else (stop, update, delete, rename a machine, check every container for updates, mark a device as known, clean up Docker, tasks, jobs, backups, pull requests, network scans, skipping an update, going back to an earlier version of a task or an agent, undoing what the autopilot did, any other change of a compose file, and every change of an `.env` or of an app's own configuration) appears as a card that Farranest writes, not the model, and only happens when you press **Confirm**. So does anything that would stop Farranest itself, such as restarting its container or Docker on its machine. The card is in your language and says the name of what it acts on instead of its number. When two things would look the same, it adds the machine, the type or the number. Once the change is done, the card has an **Undo** button too when it can be undone and you are an administrator. A script, backup plan or agent criteria on the card is shown in full with its line breaks. A skipped version and a discarded fix can be undone from the audit log; a fix comes back only while the update has no newer proposal.
- It reads the audit log and undoes a change for you, if you are an administrator. It asks first when undoing would delete something, change a setting, give a machine back its earlier name or settings, or go back past a later change of the same thing or of something tied to it: a service and its monitors, or a machine and its thresholds. The card says which change it undoes. If undoing an edit was the mistake, that can be undone too. API keys and the automatic agents can't undo.
- Logs, names and release notes reach the model marked as data, and so does the summary it starts from. It only acts without a card on what you are asking about: something you named, the page you have open, or a container that depends directly on it. Naming a service covers all its containers; naming a container covers only that one. An open incident covers the container it is about, and you can name it by its number: "incident 12". A name that is on two machines needs the machine too, and an everyday word such as `web` or `server` does not count as a name. An address for a monitor or a service counts only if you wrote that same address. What you paste does not count as named by you when it shows that it is quoted: a code block, a line that starts with `>`, a line that starts as those of a log or a terminal do, or a phrase between quotes. A name alone between quotes does count. Text pasted with none of those signs counts as yours, and so does a quote without its closing mark or with another quote inside: put what you paste in a code block to be sure. For anything else you get a card, which warns you. Naming something to say "do not touch it" also counts as naming it, so read what the chat says it did.
- It makes one change at a time, and at most three for one message without asking. From the fourth on you get a card for each; the ones you confirm do not count. If it wants to change the same thing twice while answering one message, or if going back from an update is a delicate change (a pinned image, a new version of a database, a major version), it asks you.
- The audit log records every change under your name, marked as done through the AI chat.

## Change an app's configuration or run a command

- It can [change an app's configuration](../security/#changing-an-apps-files) on the machines that allow it. The card shows the lines that go and the ones that come. Farranest then checks that the container stays up and its monitors pass, and puts the file back if they don't. It never sees or writes a password.
- It can propose [a command](../security/#commands-you-approve) on the Linux machines that allow it, when no other tool does the job. The card always appears and shows the whole command, the machine, with the hostname it reports, and the user that runs it. While the command runs, the card has a **Stop** button, and the one next to the text box stops it too. When it ends, the card shows its exit code and what it printed, without a part of the middle if it is too long for the AI, or that a person or the time limit stopped it. It is valid once and for 15 minutes. If the assistant wants to change the command, you get another card.

## Find and diagnose

- It starts each answer knowing the time, the page you have open, the open incidents and what runs on each machine, and looks up the rest.
- It finds things that are not in the lists: archived and paused monitors, archived services, and what Farranest stopped adding because you removed it. "The Library monitor is lost" is enough; you don't need its number, nor the exact spelling: accents, capitals and separators don't matter.
- **Diagnose**, on a monitor, a container, a machine or an open incident, opens a new conversation with that one as the case. With nothing broken, it says so and tells you the errors and warnings that the app wrote in its log in the last 24 hours, with how many times and when.

The assistant also searches this documentation, which comes inside Farranest and matches the version you run. Ask it "where do I set the quiet hours?" or "how do I recover an archived monitor?". Before it answers that something can't be done, it looks there, and if Farranest really can't do it, it says where it is done.

## What an agent changes in a compose file by itself

On a machine that allows it, the assistant changes these settings of the app you are asking about without a card. A value outside the range asks you first, and so does taking one of them away. A value that comes from a variable, such as `${MEMORY}`, always asks you.

| Setting | Values |
|---|---|
| `mem_limit`, `mem_reservation`, `memswap_limit`, `shm_size`, and the memory in `deploy.resources` | From 6 MB to the memory of the machine |
| `cpus`, and the CPUs in `deploy.resources` | From 0.05 to the CPUs of the machine |
| `cpu_shares` | 64 to 8192 |
| `pids_limit`, and the one in `deploy.resources` | 10 to 32768 |
| `restart` | `always` or `unless-stopped`. `on-failure`, only if the app was not on one of those two |
| `stop_grace_period` | 1 second to 10 minutes |
| `interval`, `start_interval` and `timeout` of the healthcheck | 1 second to 10 minutes |
| `start_period` of the healthcheck | 0 to 30 minutes |
| `retries` of the healthcheck | 1 to 30 |

When the file uses variables or profiles, the preview of a change that needs you takes at least 5 seconds. It does not say whether Docker Compose accepts a value: if it does not, the change is refused after you approve it, and the file stays as it was.

Farranest does not change a compose file that has a variable in the path of an `include` or an `extends`, such as `${FOLDER}/base.yaml`, or a change that opens more than 1,000 ports in ranges.

A low limit inside the range can still leave an app short later. The change is in *Activity*, with its **Undo** button.
