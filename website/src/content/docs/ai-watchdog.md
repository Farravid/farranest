---
title: The watchdog
description: What the agent that looks at an open alert can do, when it asks you, and what happens when a fix fails.
---

The watchdog is the [agent](../ai-agents/) that works when an alert opens. It reads the incident, looks for the cause and asks for one action. Farranest applies it or waits for you, according to the policy you set for that action, and then checks the result.

## What the watchdog can do

| Action | Only when |
|---|---|
| Restart the container or unit, or what it depends on | It is stopped, hung or has lost its network. A dependency that works is left alone; one that keeps falling and starting again does not work. If the monitor that fails depends on several containers and all of them work, none is restarted. |
| Run a remedy task | It is a `remedy-` task of the incident's machine. |
| Start a Proxmox guest | It is stopped, its node is online, your token [allows it](../proxmox/#let-farranest-start-guests), and it must always run. That is how every guest starts, until you mark it as stopped now and then. |
| Go back from an update | Farranest did the update, it is the container's last one, it was a patch that moved no data, its release notes were read and judged, and the container still has that version. Otherwise it only recommends it. |
| Correct a monitor | The app works, the last change to the monitor was to the statuses it accepts, and the app gives an answer it accepted before. The address never changes and server errors are never accepted. |
| Prepare a change of the app's configuration | The machine [allows it](../security/#changing-an-apps-files). You always approve it. |
| Propose [a command](../security/#commands-you-approve) | None of the others fixes it, and the Linux machine that fails allows it. One per incident. You always approve it, whatever the autopilot's policy. |

Farranest, not the model, decides whether it worked: the incident's own monitor must pass three checks in a row, over two minutes at least. If it does not, Farranest undoes what can be undone and the watchdog may try one different action. It makes two attempts at most per incident, and then leaves the case written for you. A change of configuration goes back too, unless someone changed the file later: then it stays, and the notice says so. If the AI does not finish its diagnosis, Farranest asks it once more; if that fails too, you get a notice and the case is yours.

A command cannot be undone. When it ends, Farranest checks whether the problem is gone, and says so in the incident with who approved it, the command and the code it ended with. Only administrators see the command there. On the *Overview*, the card shows the exit code and what the command printed, until you close it. If the machine does not allow commands, the watchdog writes in its recommendation which command it would be and which line of `agent.yml` allows it.

When nothing fixes it, the incident keeps the case in writing: what the watchdog read, what it ruled out and what it would try next. *Copy the case* copies it so you can ask for help elsewhere. Farranest does not send it anywhere.

An action lasts as long as its alert. If the alert closes first, what was waiting for you is dropped, and a late *Approve* tells you that nothing was done. An action that several alerts asked for stays while one of them is open. If the alert opens again, the watchdog looks at it again, three times at most, and then leaves it to you in writing. During a maintenance window nothing runs without you: an automatic action waits, and goes ahead at the end if the alert is still open.

When an action waits for you, the notice on your phone opens it with one tap. You sign in as usual and decide there: the link approves nothing by itself. The approval is for what the watchdog saw. If somebody restarted, updated or edited it in the meantime, the approval expires, nothing is done and Farranest tells you. If Farranest could not read its state when it prepared the action, your first *Approve* does nothing except read it, and Farranest asks you to look at how it is and approve again.

What you undo or reject is not proposed again. A restart, a remedy or a start is left out of that incident only. Going back from an update and correcting a monitor are left out for that same change, also in later incidents. A change of configuration that did not work, and that Farranest undid, is not tried again in that app for seven days.

After three automatic actions in a row that fix nothing, the watchdog is braked: it only proposes. *Release the brake* on its page lets it act again and changes no other setting.

If the model fails, Farranest asks again after 2, 5, 15, 30 and 60 minutes while the incident is open, and its own rule acts meanwhile.

Set each action to *automatic*, *ask* or *never* in *Automation → Pilot*, or all of them at once on the watchdog's page, which lists what each one does now. Before *automatic* is set there, you see which actions will stop asking. A change of configuration asks even on *automatic*. Pausing the autopilot stops them all, including one that was decided and had not started yet. An action that fails while paused is still undone.
