# Remote MCP servers and the Integrations catalog (2026-11-16)

Asked by the owner after the BeyondPilot Bot could not reach BeyondPilot's operator MCP server
(`https://beyondpilot.ai/mcp/operator`, OAuth with an operator account): should a remote MCP server be a kind of the
shared Integrations catalog or set per Bot, how do references sign in to one, and does the Integrations page still fit
as integrations grow. Builds on [connectors](2026-11-10-connectors.md). Clones are in `.tmp/`. Two sub-agents read the
code; a line marked "(agent)" was not opened again. Three citations were opened to check: OpenMausBot
`wire.ts:385-386`, Coder `dump.sql` availability and allowlist columns, Omnara `modes.go:15-19`.

## Where a remote MCP server is declared, and how it is signed in to

| Project | Declared | OAuth | Grant and tool policy |
|---|---|---|---|
| Coder | Organization catalog; `availability` force on, default on or off (`coderd/database/dump.sql:2867-2927`) | Backend runs it: discovery from the server's metadata, dynamic registration or a client set by hand, PKCE; one token per user, encrypted; refreshed when needed (`coderd/mcp.go:940-962,1245-1288,2479-2558`) (agent) | Per chat; allow/deny tool list per server (agent) |
| Onyx | Admin catalog, public or for chosen users and groups | Backend runs it: discovery, client metadata document or dynamic registration, PKCE; the admin chooses one shared sign-in or one per user (`backend/onyx/server/features/mcp/oauth.py:213-400`) (agent) | Per tool allow/ask/deny, MCP tools ask by default (agent) |
| Omnigent | Operator catalog file; a session opts in (`omnigent/server/mcp_registry.py:76-248`) (agent) | Backend, sign-in URLs and client entered by hand, PKCE, refreshed 30 s before expiry (agent) | Catalog and agent allowlists; allow/ask/deny (agent) |
| OpenMausBot | App-wide `mcpServers`; a bot picks by name (`packages/phone-protocol/src/wire.ts:385-386`) | Its server runs it: discovery, dynamic registration, PKCE; one token set per installation (`server/mcp-oauth.ts:371-556`) (agent) | Per-bot `mcp:server:tool` allow/deny (agent) |
| OpenClaw | Gateway-wide `mcp.servers` (`src/config/zod-schema.mcp-server.ts:31-68`) (agent) | MCP SDK's OAuth; CLI or gateway callback (agent) | Include/exclude per server; approvals remembered per tool (agent) |
| Omnara | Per agent; the OAuth secret is shared and granted onward (`internal/agentconfig/source_schema.go:98-118`) (agent) | Backend, PKCE required (agent) | Allow/ask/deny per tool, MCP tools ask by default (`internal/toolpermission/modes.go:15-19`) |
| Hermes | Per profile (`hermes_cli/mcp_config.py:210-244`) (agent) | MCP SDK's OAuth, token files (agent) | Include/exclude per server (agent) |
| OpenHands | Each user's settings, filtered per profile (agent) | Backend not in the clone (agent) | Servers per profile (agent) |

They agree that the server runs the sign-in and keeps the tokens (the agent never holds the refresh token), that the
standard MCP sign-in is discovery, automatic registration and PKCE with a hand-entered client allowed, that a token
is refreshed only when needed, and that tools are always narrowed. Five of eight declare the server once and grant it
per agent; they differ on whose sign-in it is (one per user, one shared, or the admin's choice).

## How a catalog of integrations is laid out

| Project | Layout | Search, groups | Connected vs available | Custom MCP server |
|---|---|---|---|---|
| OpenMausBot | Tiles in a side panel (`src/components/PluginsPanel.tsx`) (agent) | Search, category pills (agent) | Marketplace and Connected tabs (agent) | "MCP servers" panel with "Add server" (agent) |
| OpenHands | Card grid (`src/routes/mcp.tsx:153-213`) (agent) | Search, Installed/Library filter (agent) | Installed above Library (agent) | "Add custom" in the header (agent) |
| Onyx plugins | One-column list; "Add" opens a catalog modal (`sections/plugins/PluginAddCatalogModal.tsx:74-98`) (agent) | Search, kind chips (agent) | Page lists what is installed (agent) | Last card in the catalog modal (agent) |
| Coder | Table; own page per server (agent) | Search (agent) | Added above available (agent) | Admin's "Add server" page (agent) |
| Omnara | Instance list; catalog on its own page (agent) | Search (agent) | Connected list, then the catalog (agent) | Per agent, from a URL or the MCP registry (agent) |
| Orca | Stacked cards, two groups, seven fixed providers (`IntegrationsPane.tsx:31-72`) (agent) | None | No split | None |

Hypomnema's page follows Orca: one card per provider, accounts as rows inside it, every provider always shown. That
fits a fixed list; every reference with an open-ended list keeps what is connected apart from what can be added and
has search.

## 2026-12-03: the two open questions of #659, and the full option set

Asked by the owner with Context7 (#724) as the first server: "làm full option giống bên khác". Read in the clones.

**How the agent reaches the tools.** The token stays on the server in 5 of 6: Coder's chat loop is the client
(`coderd/x/chatd/mcpclient/mcpclient.go:122-175`), Onyx's backend is (`tools/tool_implementations/mcp/mcp_tool.py:242-258`),
Omnara's is (`internal/toolcatalog/mcp_names.go:11-29`), Omnigent re-exposes each service at `POST /mcp/{service}` and
adds the bearer itself (`server/routes/mcp_gateway.py:15-52`, `server/mcp_registry.py:306-327`), Onyx Craft gives its
sandbox only the URL and an egress proxy adds the header (`sandbox/util/mcp_config.py:35-80`, `configs.py:185-196`).
OpenMausBot, a desktop app, keeps it on the same machine. Hypomnema already has the server side: every agent lists
and calls tools through `internal/shared/toolsmcp` and the agent API (`agentapi/agentapi.go:217-222`,
`agentapi/tools.go:134`), and the service proxy holds tokens and asks per action (`serviceproxy/proxy.go`). The
control plane is the MCP client; remote tools join that list.

**Workers too.** Omnigent mounts its relay into Claude and Codex (`harnesses/codex_native/bridge.py:421-440`), Onyx
Craft gives opencode the same servers (`sandbox/base.py:277-280`). Hypomnema's workers already read the same tool list
(`node/claude/runner.go:279-290`, `node/codex/runner.go:103-110`, with `--strict-mcp-config` and
`--ignore-user-config`), so no runtime config points at a remote URL.

**Options** (Y seen in code):

| Option | Coder | Onyx | Omnigent | OpenMausBot | Omnara | OpenClaw | Hermes | Codex | Gemini CLI |
|---|---|---|---|---|---|---|---|---|---|
| No auth, static headers or API key, bearer | Y | Y | Y | Y | Y | Y | Y | Y | Y |
| OAuth: discovery (RFC 9728, 8414), PKCE, refresh | Y | Y | hand-entered URLs | Y | Y | Y | Y | Y | Y |
| Dynamic client registration | Y | Y | | Y | | | | | |
| Client ID metadata document | | Y | | | | Y | | | |
| Streamable HTTP | Y | Y | Y | Y | Y | Y | Y | Y | Y |
| SSE (legacy) | Y | Y | Y | Y | | Y | | | Y |
| stdio | | | Y | Y | | Y | Y | Y | Y |
| Connect and call timeouts | 10 s, 60 s | | 1-300 s | | | Y | Y | Y | Y |
| Tool include and exclude | Y | Y | Y | Y | Y | Y | Y | Y | Y |
| Per-tool allow, ask, deny; new tools ask | | Y | Y | Y | Y | remembered approvals | | partial | trust flag |
| `tools/list_changed` | | reload on change | | | | Y | Y | Y | Y |
| Status (connected, needs sign-in, error) | Y | Y | | Y | | | | | |
| SSRF guard | Y | Y | HTTPS only | Y | Y | | | | |
| Resources | | Y | | | | | | | Y |

stdio is offered only where the agent runs on the user's own machine; no reference starts another user's stdio server
on a shared server. Context7: `https://mcp.context7.com/mcp`, optional `Authorization: Bearer <key>` for higher
limits, tools `resolve-library-id` and `query-docs` (upstash/context7 README).
