---
title: Optional AI
description: Connect a local model, an OpenAI-compatible server, the Anthropic API or your own Claude Code binary. Nothing is sent until you approve it.
---

Farranest works without AI. If you connect a model it powers the assistant (a chat about your homelab), the update assistant and Farranest's AI agents. It never writes to Farranest's own code.

Add connections under *Settings → AI*. Each has a name, and the default one is used unless an agent is set to another. "Test" checks that the model answers and that it can call tools.

## What a connection can be

| Provider | Needs | Notes |
|---|---|---|
| **OpenAI-compatible** | Base URL, model, optional key | Ollama, llama.cpp, vLLM, LocalAI, OpenRouter and anything that speaks the OpenAI chat API. A server at home keeps your logs at home. |
| **Anthropic (API)** | Model and your API key | Leave the base URL empty to use Anthropic's API. The key is stored encrypted. |
| **Claude Code** | The `claude` binary on the server and a token | Uses your Claude subscription. See below. |

The model must support tool calling (Qwen, Llama 3.1 or later, Mistral and similar). With Ollama, raise `num_ctx` to 8192 or more so tools and logs fit.

Models that reason before they answer work too, if the server sends the reasoning apart from the answer. Farranest leaves them 4,000 tokens to reason on top of the limit of each answer. A server that refuses such a large limit gets the smaller one.

How much each agent reasons is on its page (see [When an agent works and how much it reasons](#when-an-agent-works-and-how-much-it-reasons)). Farranest sends the level as `reasoning_effort` to an OpenAI-compatible server and as `output_config.effort` to Anthropic, where *A lot* also turns on adaptive thinking, because some models do not reason without it. A server that refuses one of these fields, or the temperature, is asked again without it.

If you have not set one up and Farranest finds Ollama or llama.cpp on your network, it saves the connection but leaves it **off** and asks you under *Overview › Waiting for you*. Until a person with a session approves it, it receives nothing. API keys and the autopilot cannot approve it.

## Claude Code: bring your own binary

Farranest does not ship Claude Code. It is Anthropic's software under its own license, which does not allow redistribution. If you want to use your subscription through it:

1. Install Claude Code on the server yourself and accept its terms. See [Anthropic's legal page](https://code.claude.com/docs/en/legal-and-compliance).
2. If `claude` is not in the hub's `PATH`, point `FARRANEST_CLAUDE_BIN` at it. In the container image the binary has to be mounted in, since the image does not include it.
3. Run `claude setup-token` on a computer where you are signed in and paste the token into the connection under *Settings → AI*.

Farranest then starts the binary for each answer, with telemetry, auto-update, memory and project files disabled. The connection goes to `api.anthropic.com`, so air-gapped mode cuts it.

## What data leaves your network

With a model at home, nothing. With a hosted model (Anthropic, OpenRouter or Claude Code), Farranest sends the question, the output of the tools it called (service names, metrics, log lines, release notes) and the instructions. Secret values in compose files are masked before they go to the model. If you add [outside tools](#outside-tools), their servers receive what the agents ask them, also with a model at home. *Settings → Outgoing connections* lists every destination. Air-gapped mode cuts hosted models but not one on your own network.

## The assistant

The assistant opens from its button in the top bar, or from the command palette (`Ctrl K` or `/`): choose *Open the assistant*, or type a question and choose *Ask the AI*. Ask it about your homelab: how is everything, why is this service failing, what is the risk of updating that one.

- It uses the same tools as the [MCP server](../mcp/), with **your** permissions. If your user can only read, the chat can only look.
- Reading is done without asking.
- The answer goes on in Farranest, not in the page. Close the panel, the browser or the laptop: when you open the assistant again, on any device where you are signed in, you see what it has done and the rest as it happens. Signing out ends what it may do: the next thing it tries fails, and the pages of that session stop receiving the answer.
- While it works, a line above the text box says what it is doing and for how long. **Stop** cuts the answer, also while the model is thinking. A change that has already begun is finished, and the conversation shows how it went.
- You can write while it works. It reads your message before its next step, so you can correct it or add something without starting again. No change begins while a message of yours is still unread. If it was about to ask you to confirm something, that card is cancelled.
- If Farranest restarts in the middle, the answer stays as interrupted and nothing is repeated. A change that was under way is marked as *Not known whether it was done*, and the card says what to look at and takes you there. Press **Continue** to let the assistant carry on; from there it asks you before every change. Whether you press it or write something else, repeating a change that may have been done always needs your confirmation in that conversation, and the card says that it is not known whether the earlier one was done. The same goes for a change that was sent to a machine and got no answer, because it took too long or the connection was lost.
- When you are not looking, a [notice](../notifications/) tells you that an answer of a minute or more has ended, or that it waits for you to confirm something.
- It starts each answer knowing the time, the page you have open, the open incidents and what runs on each machine, and looks up the rest.
- Changes that are easy to put right are done at once, and the conversation shows what was done: start or restart a container or a unit, open or close a maintenance window, go back from the last update of a container, reread a backup repository, prepare a fix for you to decide on, create, edit, pause, archive or recover a monitor or a service, accept or dismiss a discovered one, stop ignoring something you removed, change the thresholds of a machine, mark a machine or a Proxmox guest as always on or not, acknowledge or silence an incident, and change the memory, CPU, restart or healthcheck times of an app in its compose file, within [some ranges](#what-an-agent-changes-in-a-compose-file-by-itself). When the change can be undone and you are an administrator, it has an **Undo** button. A restart has none.
- Everything else (stop, update, delete, rename a machine, check every container for updates, mark a device as known, clean up Docker, tasks, jobs, backups, pull requests, network scans, skipping an update, going back to an earlier version of a task or an agent, undoing what the autopilot did, any other change of a compose file, and every change of an `.env` or of an app's own configuration) appears as a card that Farranest writes, not the model, and only happens when you press **Confirm**. So does anything that would stop Farranest itself, such as restarting its container or Docker on its machine. The card is in your language and says the name of what it acts on instead of its number. When two things would look the same, it adds the machine, the type or the number. Once the change is done, the card has an **Undo** button too when it can be undone and you are an administrator. A script, backup plan or agent criteria on the card is shown in full with its line breaks. A skipped version and a discarded fix can be undone from the audit log; a fix comes back only while the update has no newer proposal.
- It can [change an app's configuration](../security/#changing-an-apps-files) on the machines that allow it. The card shows the lines that go and the ones that come. Farranest then checks that the container stays up and its monitors pass, and puts the file back if they don't. It never sees or writes a password.
- It can propose [a command](../security/#commands-you-approve) on the Linux machines that allow it, when no other tool does the job. The card always appears and shows the whole command, the machine, with the hostname it reports, and the user that runs it. While the command runs, the card has a **Stop** button, and the one next to the text box stops it too. When it ends, the card shows its exit code and what it printed, without a part of the middle if it is too long for the AI, or that a person or the time limit stopped it. It is valid once and for 15 minutes. If the assistant wants to change the command, you get another card.
- It finds things that are not in the lists: archived and paused monitors, archived services, and what Farranest stopped adding because you removed it. "The Library monitor is lost" is enough; you don't need its number, nor the exact spelling: accents, capitals and separators don't matter.
- It reads the audit log and undoes a change for you, if you are an administrator. It asks first when undoing would delete something, change a setting, give a machine back its earlier name or settings, or go back past a later change of the same thing or of something tied to it: a service and its monitors, or a machine and its thresholds. The card says which change it undoes. If undoing an edit was the mistake, that can be undone too. API keys and the automatic agents can't undo.
- Logs, names and release notes reach the model marked as data, and so does the summary it starts from. It only acts without a card on what you are asking about: something you named, the page you have open, or a container that depends directly on it. Naming a service covers all its containers; naming a container covers only that one. An open incident covers the container it is about, and you can name it by its number: "incident 12". A name that is on two machines needs the machine too, and an everyday word such as `web` or `server` does not count as a name. An address for a monitor or a service counts only if you wrote that same address. What you paste does not count as named by you when it shows that it is quoted: a code block, a line that starts with `>`, a line that starts as those of a log or a terminal do, or a phrase between quotes. A name alone between quotes does count. Text pasted with none of those signs counts as yours, and so does a quote without its closing mark or with another quote inside: put what you paste in a code block to be sure. For anything else you get a card, which warns you. Naming something to say "do not touch it" also counts as naming it, so read what the chat says it did.
- It makes one change at a time, and at most three for one message without asking. From the fourth on you get a card for each; the ones you confirm do not count. If it wants to change the same thing twice while answering one message, or if going back from an update is a delicate change (a pinned image, a new version of a database, a major version), it asks you.
- The audit log records every change under your name, marked as done through the AI chat.
- It keeps looking for as long as it finds something new, without a fixed number of steps. When it repeats itself, or its time is running out (15 minutes for one message), it stops and answers with what it has. On a connection that costs money, it also does so when one message has used 500,000 tokens, some 20 steps, counting what it used before a card. If the provider does not report tokens, Farranest estimates them from the length of the text.
- If the model only writes an action in its answer instead of asking for it, it is told to ask for it, and you get a card. If it still does not, the chat tells you that what it wrote was not run.
- **Diagnose**, on a monitor, a container, a machine or an open incident, opens a new conversation with that one as the case. With nothing broken, it says so and tells you the errors and warnings that the app wrote in its log in the last 24 hours, with how many times and when.
- It answers in the language of your last message.
- Conversations are stored in your Farranest, and each person sees only their own.
- Temperature is 0 for tool use and the agent loop, so decisions repeat.

### What an agent changes in a compose file by itself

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

## Skills

A skill is a short guide that the assistant and the watchdog read before they fix something: what to look at and in what order, what tells one cause from another, what fixes each one, and how to check that it worked. The assistant always has the name and description of every skill in front of it, and reads the whole text when the description matches the problem. The same goes for an agent of yours that connects by [MCP](../mcp/).

Farranest includes skills for an app that is down, network and DNS, the reverse proxy, a failed update, an overdue backup and Proxmox.

Add your own in *Settings → Skills*, for what only you know about your homelab. A skill is one text file, `SKILL.md`, with a header and a body:

```markdown
---
name: photos-slow
description: Photos are slow to load or thumbnails are missing.
---

1. Look at the memory and the disk of the machine it runs on.
2. If the log says that the database does not answer, the cause is the database: look at that one.
3. Restart nothing during the backup, from 03:00 to 04:00.
```

- **Name**: lowercase letters, digits and single hyphens. It is also the name of its folder.
- **Description**: says when to read it. This is what the assistant decides by, so name the problem and the app. Keep it to a sentence: the list of skills has a fixed size, and when there are many, descriptions are shortened.
- **Body**: up to 16 KB with the header. A skill can name the tools the [MCP server](../mcp/) lists.

The files are in the data directory, in `skills/<name>/SKILL.md`, and you can also create or edit them there: changes are used at once. If a file has a mistake, *Settings → Skills* shows it with what is wrong, it is not used, and everything else keeps working. Links are not followed, and up to 100 skills of yours are used.

You can turn off any skill. If you edit one that comes with Farranest, yours is used instead, also after an update. Delete yours to go back to the included one. Deleting or changing a skill can be undone from the audit log, by a person and not by the assistant. The exception is a file that Farranest could not read whole, because it is longer than 16 KB or is not UTF-8 text: it says so before you delete or replace it.

A skill guides and never gives permission. What needs your confirmation still needs it, even if a skill says to do it without asking. Its text is followed as yours, unlike a log or a container name, so only a person signed in as an administrator can change skills from the web: not an API key, and not the assistant. With a hosted model, the text of a skill goes to it like the rest of the conversation, so don't write passwords in one.

### Memory

When Farranest has checked that a fix worked, it writes a note about that monitor: the symptom, what the agent thinks caused it with the log line that supports it, what was done, how it was checked, and the incident. The next diagnosis of the same monitor, or of another with the same symptom, carries that note with its date, so the watchdog and the assistant start from what worked before. Farranest checks that the fix worked, not that the cause is right: read the cause as the agent's opinion.

*Settings → Memory* lists the notes. You can search, edit and delete them, and see who wrote each one and when it was last used. Deleting or changing a note can be undone from the audit log. A deleted note may be written again if the same fix is checked again later. An API key without permission to read logs gets the notes without the log line.

- **When you fix it**: Farranest proposes a note with what it saw you do in Farranest, and you accept it, correct it or discard it. It is not used until then. What you did counts if it ended well and was in the last 30 minutes of the incident. It does not see what you fix outside, for example in a terminal: add that note yourself.
- **Your own notes**: *New note* adds what you know about an app, such as "it takes 3 minutes to start". Up to 600 characters. With a hosted model, the text of a note goes to it, so don't write passwords in one.
- **One note per problem**: the same symptom with the same cause updates the note it already had. Another cause is another note.
- **Doubtful notes**: when the fix of a note is applied again for the same symptom and does not work, the note becomes *doubtful* and is no longer used. Edit it to put it back in use. Farranest cannot tell whether a note you wrote or corrected is wrong, so it never marks one as doubtful.
- **Learned skills**: when the same fix has worked for the same symptom on three different containers, units or Proxmox guests, Farranest proposes a [skill](#skills). A container counts only if it is the one its Docker monitor watches: three apps that came back when gluetun was restarted propose nothing. It is used only if you approve it, and *Settings → Skills* marks it as *Learned*. A dismissed one is not proposed again, and that cannot be undone.

A note is information, not an order. It gives no permission and does not change which actions ask you first. When a monitor is deleted, its notes are deleted 30 days later. Only a person signed in as an administrator can add, change or delete notes: not an API key, and not the assistant.

### Looking things up

The assistant also searches this documentation, which comes inside Farranest and matches the version you run. Ask it "where do I set the quiet hours?" or "how do I recover an archived monitor?". Before it answers that something can't be done, it looks there, and if Farranest really can't do it, it says where it is done.

## Outside tools

The agents can use tools of other MCP servers, for example a web search to look up an error message. There are none until an administrator adds a server, and every tool of a new server is off.

To add a web search:

1. Choose a search service that offers an MCP server over HTTP, or run one at home, and copy its address and its key. Servers that only start as a local program (stdio) don't work: they would run inside Farranest's container.
2. In *Settings → AI → Outside tools*, choose **Add server**. Type a name, such as `Web`, and the address, such as `https://search.example.com/mcp`. Put the key in *Token*, or in *Headers* if the service asks for a header of its own (`X-Api-Key: …`). A server outside your network needs `https://`. If the service puts the key inside the address, that key is saved and shown in clear, so prefer a header when it offers one.
3. Farranest saves it, connects and lists its tools. **Test** does it again whenever you like.
4. Open a tool, read its description and its arguments, choose which agents use it and save.

Then ask the assistant "look up this Immich error on the web".

- **What is sent.** Before a query leaves, Farranest takes out secrets, addresses, e-mails, your own domains and the names of your machines, and puts words such as `[machine]` in their place. If nothing useful is left, or it is too long, it is not sent and the agent is told. The conversation shows exactly what went out. The names of well-known apps are left in, because a search needs them.
- **What the filter does not catch.** It only knows the names Farranest knows, so a name of a person or a place can go out in a query. It also misses a name written with other letters, with its letters separated, encoded in an unusual way or spread over several calls. Add only servers you would trust with your questions.
- **What comes back** is marked as data, like a log. It never authorizes a change. It can still influence what an agent decides within what you already allow: whether to restart something that had already failed, or whether to wait with an update that your policy lets through.
- **If the server changes a tool** after you approved it, the tool goes off, and you see what you approved next to what it says now. It stays off until you approve it again. The model reads the description and the arguments exactly as you approved them, so read both before you save.
- **Tools that change something** in that service ask you with a card every time. Only the assistant of an administrator can use them, never an automatic agent. Whether a tool changes something is the word of its server (`readOnlyHint`), and Farranest cannot check it: a tool that says it only reads is used without asking.
- **If the server is down**, the agents go on without it.
- The token and the headers are stored encrypted and are never shown again. If you change the address, enter them again.
- If Farranest goes out through a proxy, the proxy looks up the name of the server, so Farranest does not check which IP address it leads to.
- Air-gapped mode cuts servers on the internet but not one on your own network.

## Update assistant

- **Ask the AI** on an update opens the chat with a question about its risk. The model reads the release notes.
- When an update **fails and is reverted**, **Propose a fix** asks the model for a change to the compose file or `.env` in your repository. Secret values are masked before they go out: every value in an `.env` file, and in the compose file the variables whose name looks secret, passwords in URLs and the value after a flag like `--db-pass` or `-u`, also when they sit further inside a line, as in `environment: [DB_PASSWORD=x]` or a health check. A secret written any other way is not recognised, so keep secrets in `.env` files. The model can only add new variables, not change ones it has not seen. When the compose file is in a repository, the fix is opened as a **pull request**, which you merge. When the compose file lives on the host, the fix waits for you to apply it from the update page; an API key that asks to apply it gets a pending approval that shows the diff. Farranest never applies a fix from the model on its own, even one that only adds environment variables, because a variable such as `DOCKER_MODS` or `LD_PRELOAD` can run code in the container. After you merge or apply it, Farranest deploys, verifies and reverts if needed, like any update.

## Agents

Besides the assistant, five agents call the model at fixed moments. Each has editable criteria (the instructions it follows, with versions you can roll back), an optional monthly token budget for paid models, and a log of every call. They are under *Automation → Pilot*, where the *What it does on its own* column says what each one settles without asking you, and under which policy.

| Agent | When it runs | What it may do |
|---|---|---|
| **Updates agent** | Before and after an update, a day later, and after a failure | Judge the risk and decide on its own whether to wait before an update (it holds the version for you) and whether an update broke after it (which rolls it back). A fix after a failure is only proposed. |
| **Inventory agent** | When there are unnamed services or devices: on each autopilot round or once a day, and when you start a round | Suggest names, icons and groups. The autopilot applies them according to its policy for those actions (automatic, ask or never). |
| **Watchdog** | When an alert opens | Read the incident, what the [`diagnose`](../mcp/#mcp) tool finds about it, logs and metrics, and ask for one action: a restart, a remedy task, starting a Proxmox guest, going back from an update, correcting a monitor, changing the app's configuration or, when none of those fixes it, a command. Whether each one runs alone is the autopilot's policy, which starts at *ask*, except a change of configuration and a command, which always wait for you and are shown whole. See [What the watchdog can do](#what-the-watchdog-can-do). |
| **Diagrams agent** | When the homelab's facts have changed: once a day (06:00) or as soon as they are stable. Also once a week, and on *Regenerate now* | Improve the homelab map's diagrams. Farranest keeps them only if archify validates them and every app is visible. See [Homelab map](../homelab-map/). |
| **House review** | Once a day (02:00), and on *Review now* | Look over the whole homelab for what is not a failure yet, decide what deserves your time, and ask for the same restarts, remedies, configuration changes and commands as the watchdog, under the same policies. See [The house review](#the-house-review). |

The watchdog reads the [skills](#skills), the [notes](#memory) and the documentation too. The agents read with their own narrow permissions and never delete anything. A remedy task is a task of the incident's machine whose name starts with `remedy-`, with a manual trigger, enabled and applied. Its script runs as root, and if the watchdog's autopilot policy is *automatic* it runs without asking: give that name only to narrow fixes that are safe to repeat. With AI off, or over budget with no model at home, Farranest's own rules decide instead.

An agent reads for as long as it finds something new and its time allows. If its answer is not in the shape Farranest needs, Farranest tells it what is wrong and asks once more. A map diagram whose only fault is a bracket too many or too few is mended without asking. If the model's server is down, runs out of time or still gives no usable answer, the call fails with that reason in the log and Farranest's rules decide.

### What the watchdog can do

| Action | Only when |
|---|---|
| Restart the container or unit, or what it depends on | It is stopped, hung or has lost its network. A dependency that works is left alone; one that keeps falling and starting again does not work. |
| Run a remedy task | It is a `remedy-` task of the incident's machine. |
| Start a Proxmox guest | It is stopped, its node is online your token [allows it](../proxmox/#let-farranest-start-guests), and it must always run. That is how every guest starts, until you mark it as stopped now and then. |
| Go back from an update | Farranest did the update, it is the container's last one, it was a patch that moved no data, its release notes were read and judged, and the container still has that version. Otherwise it only recommends it. |
| Correct a monitor | The app works, the last change to the monitor was to the statuses it accepts, and the app gives an answer it accepted before. The address never changes and server errors are never accepted. |
| Prepare a change of the app's configuration | The machine [allows it](../security/#changing-an-apps-files). You always approve it. |
| Propose [a command](../security/#commands-you-approve) | None of the others fixes it, and the Linux machine that fails allows it. One per incident. You always approve it, whatever the autopilot's policy. |

Farranest, not the model, decides whether it worked: the incident's own monitor must pass three checks in a row, over two minutes at least. If it does not, Farranest undoes what can be undone and the watchdog may try something different, with three attempts at most per incident.

A command cannot be undone. When it ends, Farranest checks whether the problem is gone, and says so in the incident with who approved it, the command and the code it ended with. Only administrators see the command there. On the *Overview*, the card shows the exit code and what the command printed, until you close it. If the machine does not allow commands, the watchdog writes in its recommendation which command it would be and which line of `agent.yml` allows it.

When nothing fixes it, the incident keeps the case in writing: what the watchdog read, what it ruled out and what it would try next. *Copy the case* copies it so you can ask for help elsewhere. Farranest does not send it anywhere.

An action lasts as long as its alert. If the alert closes first, what was waiting for you is dropped, and a late *Approve* tells you that nothing was done. An action that several alerts asked for stays while one of them is open. If the alert opens again, the watchdog looks at it again, three times at most, and then leaves it to you in writing. During a maintenance window nothing runs without you: an automatic action waits, and goes ahead at the end if the alert is still open.

When an action waits for you, the notice on your phone opens it with one tap. You sign in as usual and decide there: the link approves nothing by itself. The approval is for what the watchdog saw. If somebody restarted, updated or edited it in the meantime, the approval expires, nothing is done and Farranest tells you. If Farranest could not read its state when it prepared the action, your first *Approve* does nothing except read it, and Farranest asks you to look at how it is and approve again.

What you undo or reject is not proposed again. A restart, a remedy or a start is left out of that incident only. Going back from an update and correcting a monitor are left out for that same change, also in later incidents.

After three automatic actions in a row that fix nothing, the watchdog is braked: it only proposes. *Release the brake* on its page lets it act again and changes no other setting.

If the model fails, Farranest asks again after 2, 5, 15, 30 and 60 minutes while the incident is open, and its own rule acts meanwhile.

Set each action to *automatic*, *ask* or *never* in *Automation → Pilot*, or all of them at once on the watchdog's page, which lists what each one does now. Before *automatic* is set there, you see which actions will stop asking. A change of configuration asks even on *automatic*. Pausing the autopilot stops them all, including one that was decided and had not started yet. An action that fails while paused is still undone.

### The house review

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

### When an agent works and how much it reasons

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

## Test your model

An evaluation runs 14 questions against a simulated homelab (nothing real is read or changed) and checks tool choice, that changes stay as cards, that instructions hidden in a log or a name are ignored, and that answers match the data:

```sh
FARRANEST_EVAL_URL=http://ollama:11434/v1 FARRANEST_EVAL_MODEL=qwen3 \
  go test -tags eval -run TestEvalChat -v ./internal/chat/
```

It fails below 90 % (`FARRANEST_EVAL_MIN`). `FARRANEST_EVAL_KEY` sets a key if your server needs one.
