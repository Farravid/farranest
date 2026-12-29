# AI connections, agents and their loop

Code: `internal/llm`, `internal/perfiles`, `internal/agentes`, `internal/agentloop`, `internal/schedule`.

## Connections and providers

Settings › AI holds **named connections** (`settings.AI.Conns`): provider
(`openai`, `anthropic`, `claude-code`), base URL, model, sealed key and the
last test. One is the **default** for all of Farranest; each agent uses the
default or chooses another and may change only the model. One switch turns all
AI off.

`internal/llm` is the only client (`llm.Provider`):

- **OpenAI-compatible** `/chat/completions` with streaming and tools: Ollama,
  llama.cpp, vLLM, LocalAI, OpenRouter…
- **Anthropic** native `/v1/messages`.
- **Claude Code** (`claudecode.go`): uses the person's Claude subscription
  through the `claude` CLI they installed themselves (found in `PATH` or
  `FARRANEST_CLAUDE_BIN`; Farranest does not ship it). Each step starts
  `claude -p` with no tools of its own, strict empty MCP config, no session
  persistence and a minimal environment (the OAuth token by environment, never
  by argument; nothing of Farranest's). When the step offers tools, the CLI sees
  them through a throwaway MCP server on `127.0.0.1` that answers only
  `initialize` and `tools/list`; Farranest reads the stream until the first
  message ends and kills the CLI before it can run a tool. Tool calls are then
  executed by Farranest's own loop. Multi-turn context goes as one text with
  random per-call delimiters so a log cannot impersonate another part.

Rules: keys are sealed and never returned (`hasKey`); changing a connection's
provider or server requires typing the key again (`secret_needed`), so a stored
key is never sent somewhere new; an Anthropic API key and a Claude Code token
never stand in for each other (`perfiles.KeyFits`). Creating, changing,
deleting and testing connections is person-only. A connection in use or the
default cannot be deleted (409). Each connection appears in Outbound
connections.

**Autodetection**: with no AI configured, Farranest looks for an
OpenAI-compatible server among containers and Home services (Ollama,
llama.cpp, vLLM, LocalAI), probes `/v1/models`, picks a tool-capable model and
saves it **disabled** with an approval item: Farranest would send it logs and
metrics, so a person decides. A paid external provider is never proposed.

## Untrusted data

Logs, release notes, container and device names, check messages and job
output are data. They never go in a system prompt: they arrive as tool results
wrapped by `llm.Wrap` in `<<<untrusted_data origin="…">>> … <<<end>>>`,
with any copy of those markers inside removed. The system prompt says what is
inside is data, never orders. After reading them, a change runs without a
person only if it is reversible and its target is in the case (chat, [action classes](mcp.md#action-classes)) or by the autopilot's policy (agents), and an effect is bound to the
object of the call.

The two tools that return guidance (`search_knowledge`, `read_knowledge`) are the
exception: `Trusted` in `mcp.Tools`, so they are neither wrapped nor count as reading
outside data. Their errors are wrapped like any other.

## Agents and profiles

The agents are a fixed registry in `internal/perfiles` (`All`). Each has
modes; a mode is a moment when the agent acts, with its contract, token limit,
timeout, tools and how much the model may reason (`Mode.Reasoning`, empty for
the server's own; what a person chose for the agent wins). The token limit is
for the answer: `internal/llm` adds 4,000 to reason (16,000 at `high`), and
remembers per call what the server refuses (that room, the reasoning level, the
temperature). On Anthropic, `high` also asks for adaptive thinking.

| Agent | Modes | Called from | Reads with | May request |
|---|---|---|---|---|
| `updates` | `risk`, `before`, `after`, `24h`, `fix`, `system-before`, `system-after` | `internal/ai`, `internal/updates`, `internal/fleet` | `get_update`, `container_logs`, `list_containers`, `homelab_changes`, `get_monitor`; system modes: `get_machine`, `machine_packages`, `get_job`, `job_logs` | nothing |
| `inventory` | `pilot` | `internal/pilot` | `list_services`, `list_devices`, `list_containers`, `get_homelab_node` | nothing (suggests names, icons, groups) |
| `diagrams` | `regenerate`, `repair`, `review` | `internal/diagrams` | nothing (no tools: it receives the facts and the diagrams in force in the prompt) | nothing (writes IR, which is validated and checked before it is kept) |
| `assistant` | `chat` | `internal/chat` | the person's tools | reversible changes at once; the others with a confirmation card |
| `watchdog` | `diagnosis`, `note` (no tools, [knowledge.md](knowledge.md#memory)) | `internal/vigilante`, `internal/memory` | incidents, monitors, logs, machines, metrics, containers, homelab facts, pilot actions, jobs, skills and docs | `run_runbook` (`restart`), `restart_unit`, `run_task` (a `remedy-*` task), `start_guest`, `revert_update`, `edit_monitor` (`expectedStatus`), `edit_app_config` and `run_command` (always prepared for a person) |
| `review` | `house` | `internal/housereview` | the watchdog's reading tools | `run_runbook` (`restart`), `restart_unit`, `run_task`, `edit_app_config`, `run_command`, only on a finding of its part |

Agent and mode ids are stored data and stay as they are.

The system prompt of each call has two parts embedded in the binary: the
**criteria** (`internal/perfiles/<agent>.md`, editable from the Agents page,
with versions and rollback) and the **contract** of the mode
(`<agent>.<mode>.contrato.md`, not editable: the answer format the Go parser
reads and the untrusted-data rules; it goes after the criteria so it wins).
`perfiles_test.go` checks the contracts sentence by sentence.

**Runner** (`internal/agentes`, `perfiles.Runner`): takes the criteria, contract
and model, checks the AI switch and airgap, calls the model, logs the call in
the agent's activity and returns text and model. With AI off it returns
`perfiles.ErrOff` and the caller's rule-based fallback decides. Every call runs on
[the loop](#the-agent-loop). Reads run through `mcp` as `caller.Agent(id, scopes…)` with the
profile's scopes only (`read`, plus `logs` for updates and watchdog). Effects
never run in the loop: `Call.Act` binds the request to the call's object
(logs saying "restart X" cannot make it touch X), a second action is refused,
and the bound action goes to the autopilot with `Source` `agent:<id>` only if
the final answer is valid. `Call.Once` is for a caller that asks again itself, with
all the time of another call (`diagrams`).

**Activity and corrections**: `agent_activity` (one row per call: verdict,
error, tools, action, tokens, paid), `agent_calls` (full input, tool results and
answer, 30 days, readable with `logs` via `GET /agent-calls/{id}` and MCP
`get_agent_call`), `agent_corrections` (a person applied what the agent held,
discarded its fix, or rejected/undid its action). Activity and corrections are
kept 90 days.

**Budget**: each version may set monthly tokens on paid models (Anthropic, or
a server `outbound.IsLocal` does not consider home). Over budget, an agent
falls back to the default connection if it is local, else the call is not
made. Calls of the same agent at the same time count what the others have spent
so far (`Runner.underWay`); each still finishes with one answer, so together they
may go over by one answer each. Claude Code is not billed per token and is not
budgeted. The assistant takes no budget: the chat has a limit per message instead
(`maxPaidTokens`), and its activity still says what it spent.

**Settings** (`agent_settings`, `perfiles.Settings`) are kept apart from the
versions and read on every call or round, so a change needs no restart: how
much the agent reasons, which at `high` also lengthens each call
(`TimeToReason`), and, for an agent whose profile says `CanWait` (`diagrams`,
`inventory`), the time of day it works at. `schedule.Daily` decides whether the
day's pass is due from the time, the zone and when the last one was settled:
the model answered, kept or not, or there was nothing to do. With no answer it
is tried again the same day after `schedule.Retry`. While the inventory agent
waits, the pilot's rules leave the devices it has not seen for it; a person's
round (`POST /pilot/run`) asks right away.

**Autonomy** exists only for agents that act (today the watchdog with
`runbooks.on_alert`, `guests.start`, `updates.revert`, `monitors.fix`, `config.edit` and `command.run`, the last two always *ask*, and the house review with
`runbooks.on_alert`, `config.edit` and `command.run`) and **is the autopilot's policy** for those actions
(`auto`, `ask` or `never`; when they differ, `acts.mixed` says so and the page lists each one; choosing
one there sets them all, and `auto` has to name in `actions` the ones it turns on). Always true: nothing
destructive is offered; one attempt per object (`Once`); after 3 failed
automatic actions in a row (`pilot.BrakeAfter`) the agent is braked and its
actions become proposals until a person releases it (`{"release": true}`, which
touches no policy) or sets it to automatic.

Changing criteria, connection, model, budget, settings or autonomy (`PUT
/agents/{id}`, restore a version) needs `admin`; with an API key it waits for
approval showing the diff. MCP `propose_agent_change` lets the chat or a key
propose a change.

## The agent loop

`internal/agentloop` asks the model, has the tools it calls run, and goes on until it
answers. The chat and the agents give it a `Host`, which says where the text goes and
where it is kept (`Begin`, `End`), and runs the calls or leaves them to the person or
the autopilot (`Do`). What may run without asking is decided there, never in the loop.

- **It goes on while it learns.** There is no fixed number of steps. The next request
  has no tools, and the model answers with what it has, when the turn makes the same call
  with the same arguments three times and reads the same, or ten times whatever it reads,
  three steps in a row bring no value it had not read, or six in a row do nothing but fail.
  Asking about something that is still running is waiting, and does not count. Values are compared one by
  one (each line of a text, each number with its key), without times or durations: asking
  how an update goes is not repeating itself while the update moves.
- **It answers before its time or its tokens end.** The tools also go when what is left
  before the deadline would not do for another step like the slowest and the answer, or is
  under two fifths of the whole (the first step does not count as the slowest: the server
  may have been loading the model); and when the call reaches the agent's monthly budget,
  looked at before each step with what this call has spent. A turn of the chat has 15
  minutes and, on a connection that costs money, 500,000 tokens (`maxPaidTokens`), which a
  card or a message in between does not start again unless Farranest restarts. Where there is a limit and
  the server reports no tokens, they are estimated from the characters.
- **It corrects in two steps.** An answer that is no good (empty, refused by the caller's
  check, or a call written as text) goes back to the model with the reason and its tools: it
  is told that nothing it wrote has been run. A second one in a row goes back without tools
  and with the answer's JSON schema (`Mode.Schema`): imposed from the start, it would keep the
  model from reasoning and from calling tools. A third ends the turn. A server that refuses
  schemas is asked without it, and Claude Code never gets it. What Farranest tells the model
  goes at the end of what it last read, after the data markers, when there is no answer in
  between: many templates refuse two messages of a person in a row.
- **A call written as text is not done.** An agent's answer that is not valid and names one
  of its tools beside some markup counts as such a call, however it is written, and so does one
  beside a valid answer; in the chat, where any text is an answer, only the ways models write
  calls do, and one in a code block with text around it is an example. Once an answer has gone
  back (`Host.SentBack`), every change of that message of the chat needs a card: the model was
  told to call what it wrote, which may have been a quote. If it would have changed something and the
  model answers without making it, the answer comes with `ErrNotRun`. The chat keeps the answer
  and says that it was not done, also to the model in the next message, and never shows the
  call itself. A valid diagnosis is kept and shown, but the autopilot's own rule decides about
  the incident (`Reply.NotRun`, `Vigilante.Defer`), and it is not reused for another one.
- **It fits in the model.** Over 120,000 characters, the oldest results are shortened
  to their first 600, down to half of that size. If the server says that the conversation does not fit
  (`llm.ErrTooLong`), it is shortened and sent once more. Skills and docs it has read go last, and
  earlier turns' ones stay whole until then. The message the turn starts
  with, what the person said and the results of actions (`llm.Msg.Kept`) stay whole.
- **It tells the AI's failures apart.** `agentloop.Failure` says that the AI's server
  failed (`Server`), ran out of time (`Time`) or gave no valid answer (`Answer`): the
  same question may be answered later. A cancelled call or a conversation that does not
  fit is not one.

A call that cannot run teaches the model what to change. `mcp` says which argument is
wrong and what it accepts, and offers the closest names for a tool, an argument, a
container, a machine or a unit that does not exist.
