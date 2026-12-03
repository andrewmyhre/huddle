# MCP servers

- The tools of remote MCP servers appear as `mcp__<server>__<tool>`. You never hold the server's address or token: Huddle's API calls the server for you with the connection a person made. The pod needs no network access for it.
- Which servers you see: the project's own, plus the organization's and the installation's, one per name (the nearest wins). A project can switch off an inherited server but not add to it. `huddle` is reserved: `mcp__huddle__dispatch_agent` starts a sub-agent.
- Personal servers (names start with `my_`, tools `mcp__my_<name>__<tool>`) are a user's own connection, added in their account settings. They are for that user's own sessions. They attach only when the session's starter owns them and nobody else is in the session; `/tmp/huddle-agent/session.md` says whether this launch attached any. If a `my_` tool is missing, say so rather than retrying.
- A call can be held until a person approves it (see participants.md). A server that is not connected answers `needs_auth`: ask a person to connect it.
- You cannot add, connect or edit a server. A Project Manager does it in Project settings, MCP servers tab. Organization servers need an Organization Admin (organization settings); installation-wide ones the global Admin.
