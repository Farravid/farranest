# Chat

Code: `internal/chat`, `src/components/Chat.tsx`, `src/lib/chatTurn.ts`, `src/lib/chatCard.ts`.

A chat for the person looking at the panel. It is not another door: it uses
**the same tools as MCP**, filtered and run **with the chatting user's scopes**
through `caller.Doer`. Chat routes are person-only.

A turn: the person's message is stored; the model gets a fixed system prompt
(no outside data), the 30 messages before the last question, everything since it, and
the user's tools. The results of earlier turns are shortened. Read-only tools
run as the user and their result goes back to the model.

**The turn belongs to the hub** (`live.go`), not to the request: `POST …/messages`,
`POST /chat/actions/{id}` and `POST …/continue` answer 202 and the turn goes on by itself.
There is one at a time per conversation, held in memory (`Service.live`) and marked in
`chat_conversations.turn_at`. No query runs with a lock of the chat held, and no lock is taken with
rows open: with four connections for the whole hub, either one stops it (the rule on
queries in [ARCHITECTURE.md](../../ARCHITECTURE.md#rules-for-all-code)).

- **Following it.** `GET /chat/conversations/{id}` gives the messages, the text so far included,
  and `turn` (`id`, `seq`, `elapsedMs`, `stopping`). Each step then arrives as a `chat-turn` event of
  `/events`, sent only to the pages of its person (`Hub.PublishTo`): `event` is `message`, `delta`,
  `tool`, `confirm`, `error`, `stopping` or `done`. A page applies those with a higher `seq` and reads
  the conversation again when one is missing and each time it connects (`src/lib/chatTurn.ts`).
- **Permissions.** Every tool runs with the scopes of whoever started the turn, looked up again
  at each call. When that person's session has ended (`caller.Caller.SessionID`), the next tool fails.
- **Writing meanwhile.** The message is kept as `queued`, and goes in as the person's after the
  results of the calls under way, before the next request to the model (`Turn.take`). It is part of
  the same turn (`chat_messages.during`): it counts for what the person has named, and does not start
  the count of changes again. An open card is rejected, as when they write after the turn. Every
  change of the chat, with a card or without, goes through `Turn.change`, which does nothing while
  a message waits to be read.
- **Order.** Messages are kept as they come; `history` alone puts them in the order the APIs ask for:
  each call with its result right behind, and then what the person wrote, joined.
- **Stopping** cancels the request to the model and what had not begun. A change already begun
  finishes and its result is kept.
- **A change is written down before it begins** (`Turn.act`), and a card is taken with one
  `UPDATE … WHERE state='pending'` (`Service.claim`), so two pages cannot do it twice. When Farranest
  starts, `Service.Recover` closes the turns it finds marked: a change that had begun becomes
  `interrupted`, because nobody knows whether it was done, and nothing runs again. A person
  presses Continue; after a restart every change of that turn needs a card. A change with no known end
  (`interrupted`: a restart, a turn that broke, the three minutes it has, or `no_answer`, which is what
  the API says of an order that was sent and got no answer, `fleet.NoAnswer`) makes any other on the same
  target need one in the whole conversation (`Service.unsure`), and that card says so. The web says what to look at to find out
  (`whatToLookAt`, `src/lib/chatCard.ts`).
- **Notices.** A turn that waits for a card, or that ends after a minute or more, sends an info
  notice (`chat.confirm`, `chat.done`) unless a page with the chat in view says within 10 seconds
  that it was seen (`POST …/seen`). The text does not say what the conversation is about, because
  channels belong to the whole install.
- **Where it starts from.** `chat.House` puts before the turn's question the date and time, the
  open page and what it shows, the open incidents and what runs on each machine, in at most 2,000
  characters. It reads through `caller.Doer` as the person and goes through `llm.Wrap`. It is not stored
  and does not count as said by the person. As it carries names from outside, a turn that has it does
  without asking only what is in the case.

A change goes through `Judge` ([action classes](mcp.md#action-classes)). It is **done without asking** when
it is `reversible`, it is the first change of that answer, this message has brought
fewer than three changes without asking (`maxUnasked`; the ones the person approves do not
count), nothing in this turn has already acted on its target, and either the turn has no summary of the house and the conversation
holds no untrusted data, or its target is in the case. The message keeps what was done and its result, and the audit has it as the
user's (`<user> (AI chat)`). It runs with `Caller.Unasked`, so it does not count as
the person's approval: a revert that needs one becomes a card. `audit.Watch` tells the
chat which entry it recorded; if that entry has an undo and the user is an
administrator, the message offers it (`action.undo`, `POST /audit/{id}/undo`).

Any other change **does not run**: Farranest writes a confirmation card from the
tool, its arguments and the names of what their ids stand for (`Verdict.Names`; never model text) and the turn stops; confirming runs it as the
user, offers its undo as above, and the turn continues; cancelling tells the
model the person rejected it. A pending card
expires in 1 h. If the conversation already holds untrusted data, the card says so
(`tainted`). The web sends the open page with each message
(`chat_messages.page`). Model text is shown as text: no HTML, no auto-links.
Conversations are per user (not even an admin sees another's), at most 200 per
user.

**The panel shows one conversation at a time** (`ChatDrawer`), or their list (`DrawerState.list`).
`useChat` changes conversation in place: what a request under way brings back (its error, its refused text) goes to
the conversation that made it, not to the one on screen. Drafts are per conversation (`src/lib/chatDrafts.ts`), in
the memory of the page. With the list in view no answer counts as seen. The list is read again on `chat`
and on the first event of each turn, which is when a new conversation has its title. Deleting stops
the turn (`Service.Delete` calls `Stop`, not `stopAll`: an approved command goes on) and removes the rows.
