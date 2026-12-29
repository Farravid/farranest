---
title: Outside tools
description: Let the agents use tools of other MCP servers, such as a web search.
---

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
