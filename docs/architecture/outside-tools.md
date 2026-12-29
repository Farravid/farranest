# Outside tools

Code: `internal/outside`, `internal/redact`.

`internal/outside` lets the agents use tools of MCP servers that an administrator adds in
Settings › AI (`outside_servers`, `outside_tools`). Streamable HTTP only: stdio would run a
program inside Farranest's container. `outside.Service` wraps the MCP server of the house:
`Defs`, `Judge` and `Invoke` take the outside tools themselves and pass the rest on. The MCP
that Farranest serves does not offer them.

- **Name**: `<server>__<tool>`. No tool of the house carries `__`, so none can be
  impersonated, and `mcp.Outside(name)` tells them apart.
- **Pinned**: `approved` keeps the title, description, arguments and `readOnlyHint` the person
  approved, and that copy is what the model reads. `Test` lists the tools again, and so does
  every call before it sends anything: if the definition is not the approved one, the tool goes
  off until a person approves the new version. `PUT …/tool` carries the mark of what the
  person had on screen and answers 409 when it is no longer that. The schema stays as text and is
  decoded only for a tool in use; over 16 KiB, only its hash is kept (`tooBig`) and the tool cannot be
  approved. `Defs` reads only the approved rows.
- **Per agent**: each tool is off until it is given to an agent. A tool without `readOnlyHint` can
  only be given to the assistant, only an administrator's chat gets it, and it is always `ask`.
  The arguments of its card are the filtered ones, exactly what will be sent.
- **What goes out** (`filter.go`): only arguments the approved schema declares, up to 2000 bytes.
  `redact.Text` takes the secrets out, and then addresses, e-mails, own domains and names of
  machines become `[address]`, `[email]`, `[host]` and `[machine]`, and the user in a home folder
  `[user]`. The call is withheld, and the
  agent told why, when nothing useful is left, when it carries encoded text or when the names
  cannot be read. `Result.Sent` is what went out, and it replaces the arguments in the
  conversation and in the activity.
- **What comes back**: up to 1 MiB and 20 s (2 MiB for all the pages of the list), through `llm.Wrap`. A conversation that has an outside
  tool counts as having read outside data from its first step, because the model reads the
  server's description.
- **Network**: through `internal/outbound`, optional unless the server is at home. No redirect is
  followed. `Home` is decided when the address is saved, and each connection checks that the IP is
  still on that side, so a server of the internet cannot point its name at the house. Home is only
  private addresses, all of them; loopback counts if it was typed as such, and link-local never. With a
  proxy, the proxy resolves the name and this check does not apply.
- **Down**: its tool answers that it is not there, and for one minute no call tries it again. The
  list of tools comes from the database, so no agent waits for a server to start.
- **Secrets**: token and headers are sealed together in the field `outside.<id>`. The API gives
  only `hasToken` and the names of the headers. Another address drops them and turns every tool off.
- **Memory**: an answer from outside is neither the proof of a note nor copied as its cause.
