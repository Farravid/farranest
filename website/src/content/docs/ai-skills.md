---
title: Skills and memory
description: Guides you write for the assistant and the watchdog, and notes about fixes that worked.
---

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

## Memory

When Farranest has checked that a fix worked, it writes a note about that monitor: the symptom, what the agent thinks caused it with the log line that supports it, what was done, how it was checked, and the incident. The next diagnosis of the same monitor, or of another with the same symptom, carries that note with its date, so the watchdog and the assistant start from what worked before. Farranest checks that the fix worked, not that the cause is right: read the cause as the agent's opinion.

*Settings → Memory* lists the notes. You can search, edit and delete them, and see who wrote each one and when it was last used. Deleting or changing a note can be undone from the audit log. A deleted note may be written again if the same fix is checked again later. An API key without permission to read logs gets the notes without the log line.

- **When you fix it**: Farranest proposes a note with what it saw you do in Farranest, and you accept it, correct it or discard it. It is not used until then. What you did counts if it ended well and was in the last 30 minutes of the incident. It does not see what you fix outside, for example in a terminal: add that note yourself.
- **Your own notes**: *New note* adds what you know about an app, such as "it takes 3 minutes to start". Up to 600 characters. With a hosted model, the text of a note goes to it, so don't write passwords in one.
- **One note per problem**: the same symptom with the same cause updates the note it already had. Another cause is another note.
- **Doubtful notes**: when the fix of a note is applied again for the same symptom and does not work, the note becomes *doubtful* and is no longer used. Edit it to put it back in use. Farranest cannot tell whether a note you wrote or corrected is wrong, so it never marks one as doubtful.
- **Learned skills**: when the same fix has worked for the same symptom on three different containers, units or Proxmox guests, Farranest proposes a [skill](#skills). A container counts only if it is the one its Docker monitor watches: three apps that came back when gluetun was restarted propose nothing. It is used only if you approve it, and *Settings → Skills* marks it as *Learned*. A dismissed one is not proposed again, and that cannot be undone.

A note is information, not an order. It gives no permission and does not change which actions ask you first. When a monitor is deleted, its notes are deleted 30 days later. Only a person signed in as an administrator can add, change or delete notes: not an API key, and not the assistant.
