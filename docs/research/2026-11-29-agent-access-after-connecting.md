# What agents may use right after the owner connects a new account

2026-11-29. Question: when the owner connects a new Connection (Google, Lark, WhatsApp, Telegram...), may Bots use it
at once? Trigger: on 2026-11-29 he linked Telegram and his unrestricted main Bot could not use it until he turned on
"Use in chats" ("hypo mặc định full quyền mà"). He agreed to a design being researched; he has **not** approved one.
Code read on `origin/main` 44c46cd0 (the checkout is behind; read with `git show`). References: clones in `.tmp/`,
commit in the table. Nothing was run against a live system.

## What we do today

- `connections.chats` is `NOT NULL DEFAULT 0`, "the owner's own switch, off until he turns it on"
  (`orchestration/migrations/00037_agent_integrations.sql:8-9`, issue #103 step 3: "Agents use an account only when
  the owner says so", `ARCHITECTURE.md` near "The coordinator may use, in any chat"). No decision record; #103 gives
  no reason beyond that sentence and the references' "writing asks or is off" row.
- A Bot's pi may use a Connection only if `c.Chats && Bot.Connections.Allows(...)` (`orchestration/botaccess.go:107`).
  A Bot without a list (`Limited=false`) gets every Connection that is on; a limited Bot also needs the name on its list
  (`Allows`). Off means off for every Bot, even an unlimited one.
- Other readers of `chats`: the coordinator token `c.Chats && !c.User()` (`agentapi/agentapi.go:332`); a Run created by
  a coordinator needs it at creation (`orchestration/agents.go:72`) and a worker re-reads it at every call
  (`agents.go:332-335`, `May`); Superset (`clientapi/superset.go:108`); the grant card lists only Connections that are on
  (`orchestration/connectionrequests.go:82`, `:390`). The owner's own token ignores it (`agentapi.go:324-327`).
- **Device Connections** (WhatsApp, Zalo, Telegram) and app sign-ins are `User()` (`connections.go:131-137`). A worker never
  gets them (`May` has `!c.User()`), nor does the coordinator token or a plain Routine script
  (`agentapi.go:332`, `:368`). A Bot's pi gets them only on **the owner's turn** in its chat (`agentapi.go:415-440`,
  `botMay`; `OwnerTurn` = last input is his own message, a Channel person's message or a wake-up ends it,
  `orchestration/chats.go:1036-1066`), or in an owner-marked "read" Routine while its run goes (`agentapi.go:352-362` (Routine read) and `:376-400` (chat read run),
  `readRun`). So a new Telegram switched on reaches Hypo's chats on his turn and read Routines, not Runs.
- Non-user Connections (Google OAuth, AWS role, Superset, git host) that are on and allowed reach: any chat of the Bot
  including a Lark Channel chat where the sender is not the owner (Channel modes `allowlist`/`everyone`,
  `ARCHITECTURE.md:3659`, `:3696`; the owner-turn rule applies to user Connections only), and **unattended Routine runs**
  (`agentapi.go:366-369`; `:343` comment "A Routine's run is never the owner's turn"). Writes there ask: a `NeedsCare`
  action defaults to ask, reads and easy changes to allow (`serviceproxy/catalog.go:66-72`); a Routine's request is held
  30 minutes for an Approval (`ARCHITECTURE.md:2923-2928`).
- **Linking again keeps the switch** for every kind: all of OAuth, app, account, role and device end in
  `SaveServiceConnection` -> `UpsertConnection`, whose `ON CONFLICT ... DO UPDATE SET` does not name `chats`
  (`orchestration/queries/hosts.sql:36-43`; callers `integration/integration.go:547`, `app.go:111`, `account.go:215`,
  `aws.go:164`, `device.go:288`, `larkuser.go:395`). **Disconnect then connect resets it**: `RemoveConnection` deletes the row
  (`connections.go:386`), as it does the action policies (comment there: "starts from the defaults").
- The owner sees the switch only after connecting, as "Use in chats" on the account (`web/src/features/settings/service-cards.tsx:1887-1915`);
  the Bots page says "No account is switched on for chats. Switch one on in Settings" (`bots/bot-access.tsx:420-424`).

## What the references do

Only products with several agents sharing connected accounts, whose connect code was read. "After connect" is what an
agent may use once the account exists.

| Ref (commit) | Default after connecting | Where access is chosen | Main vs limited | Read vs write | Connect again |
|---|---|---|---|---|---|
| OpenMausBot (c175749a8) | **On for every bot**: no scope record = "every connected app, read and write" (`packages/phone-protocol/src/connector-scopes.ts:1-4`; `server/connector-verdict.ts:138-146` no grants = legacy all tools). Docs: "Nothing changes until you assign" (`docs/composio.md:217-219`) | On the bot (Access: per app `read`/`write`, optional account ids, `connector-scopes.ts:17-22`); an app with no account list = every account, a listed set excludes a new account | A bot with a record is limited to it; imported bots start with none (`composio.md:221`) | Yes: `read` refuses non-read verbs (`connector-scopes.ts:39-49`) | New account id; limited bot with an account list does not get it (`:20-21`) |
| Omnara (2ef7f95) | **Off**: nothing launches until an agent profile is chosen (`docs/integrations/github.mdx:28`); a secret is visible to a project only by grant (`docs/organization/secrets.mdx:27`) | On the agent's config (`mcp` entries, `docs/agents/configuration.mdx:191`) | No main agent | MCP tools default `always_ask`, `default_enabled: false` allowed (`docs/tools/mcp.mdx:49-50`) | Same owner+name = new version of the same secret, no config change (`mcp.mdx:124`) |
| Onyx (da837e6) | **Off**: new MCP tools are enabled on the server (`server/features/mcp/api.py:1720`) but reach a persona only through `Persona__Tool` rows (`db/persona.py:2151-2200`) | **While connecting**: the connect request carries `enable_chat`, `action_policies` (`api.py:3205-3229`, `models.py:427`); the form starts `undefined` (`web/src/sections/actions/modals/MCPServerDetailsPage.tsx:171`) | Default chat persona is one target among others | Action policies on the connect request (`api.py:3213-3222`) | Existing server with `enable_chat` unset keeps it (`api.py:3224-3225`) |
| Omnigent (2641a4a) | **Off**: callback only stores the user's credential (`omnigent/server/routes/connections_base.py:171-208`) | On the agent bundle: `tools: [..]`, "`[]` enables no tools"; admin `allowed_users` (`examples/mcp-registry/README.md:293`, `:345`) | No main agent | Tool allowlist; sending off by default is in our note 2026-11-10-connectors, not re-read | Replaces the user's connection (`store` keyed by user) |
| Open WebUI (b0e6098) | **Off**: no grants = private, admin only (`backend/open_webui/utils/access_control/__init__.py:146-165`) | On the connection (`config.access_grants`) | Admin always keeps access | none | not traced |
| Dify (55b4bd7d) | **Off for apps**: a credential is made with workspace visibility `ALL_TEAM` (`api/services/tools/builtin_tools_manage_service.py:287`) but `is_default` false (`models/tools.py:111`); an app's agent names provider, tool and `credential_id` (`core/agent/entities.py:9-19`) | While connecting (visibility) and on the app (tools) | none | none | Same name refused (`:274-281`); update is a separate call |
| LibreChat (9529c99) | **Off**: creating an MCP server attaches it to no agent (`api/server/controllers/mcp.js:433-491`); an agent's `tools` list is explicit and filtered (`controllers/agents/v1.js:553-600`) | On the agent | none | none | not traced |
| OpenClaw (e0cdb71ce) | Channel account with no binding: no agent is picked in a multi-agent setup (`docs/channels/channel-routing.md:108`; `agent-bindings.md:65`). MCP servers are in gateway-wide `mcp.servers` (`docs/tools/mcp.md:~120-140`); per-agent grant only for "Allow Always" (`:160`). No per-agent MCP list found: not verified | Bindings per agent and account | Fallback owner only when sole agent | approvals, per-agent | not traced |
| ChatGPT, Claude (docs, not code) | Not stated: ChatGPT permissions "determine when ChatGPT asks before reading or taking an action" (https://help.openai.com/en/articles/11487775-connectors-in-chatgpt); Claude connectors are enabled "for individual conversations via the + button", start state not stated (https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp) | per chat / per permission | none | yes (ChatGPT: allow read vs all) | not stated |

No such mechanism or not traced: Hermes, Paperclip (secrets are referenced by agent config; no connect flow found),
inbox-zero, OpenHands, MemoryOS (single agent or single owner).

**Common default: off for agents until granted, 6 of 7 code references** (Omnara, Onyx, Omnigent, Open WebUI, Dify,
LibreChat; OpenClaw's account routing is explicit too). The exception is **OpenMausBot, 1 of 7: on for every bot with
no record**, and it is the one closest to ours (one person, several bots, shared accounts, an "unrestricted" bot). Its
on-by-default has a counterpart: a bot given any record is limited, imports start empty, and writes can be scoped
`read`. Where access is chosen: on the agent (5), while connecting (Onyx, Dify).

## Recommendation (inference unless a From is named)

1. **New Connection, non-user kinds (Google, Lark app, AWS, Superset, git host)**: keep `chats` off. From: Omnara,
   Onyx, Omnigent, Open WebUI, Dify (off), and our rule "Agents use an account only when the owner says so".
2. **New Connection, owner's own accounts (device kinds and app sign-ins, `User()`)**: ask once at connect time with a
   switch "Let your Bots use this account" **on by default for these only**. From: OpenMausBot (all connected apps for
   an unrestricted bot); these kinds already need the owner's turn and never reach Runs, workers or plain Routines
   (`agents.go:335`, `agentapi.go:332,368`), so "on" widens only what an unlimited Bot does on his turn and what its
   owner-marked read Routines may read (unattended, reads only). Departure from the
   common default (off), reason: his explicit request ("hypo full quyền") and the narrower reach of these kinds.
   Inference: the split by `User()`.
3. **Where the owner chooses**: in the connect flow itself, one switch, shown before finishing **for every kind**, so
   that a new account is never off without his seeing it: it starts on for rule 2's kinds and off for rule 1's, and he
   can change either. Without it on rule 1's kinds, the next Google or Lark account would repeat what started this
   note. From: Onyx (`enable_chat` in the connect request); the start value by kind is rules 1 and 2. The Settings
   switch stays as it is.
4. **Existing Connections that are off**: never flipped. A migration adds nothing; only new rows follow the new
   default. A row of `chats=0` today may be a deliberate choice (#103) and the column cannot tell the two apart. From:
   OpenMausBot "Nothing changes until you assign" (`composio.md:219`).
5. **Linking again**: keep the switch (already so, `hosts.sql:36-43`). Disconnect then connect is a new account and takes
   the new default. From: Omnara (re-auth keeps config), Onyx (unset keeps). Our reset on disconnect already matches
   the action policies' reset.
6. **Limited Bots** are unchanged: their list still decides. From: OpenMausBot (a record limits; an account list excludes
   a new account).
7. **Writes**: unchanged; no new rule. Action defaults already ask for `NeedsCare`.
8. Left out, since no reference does it: a per-kind schedule, a timed auto-off, a "grant to all Bots" button.

## Risks, migration, open questions

- Who can newly read what: with rule 2, Hypo can read the new device account whenever the owner types to it, and in an
  owner-marked read Routine while it runs (`agentapi.go:352-362` (Routine read) and `:376-400` (chat read run)). Non-user Connections are not changed. The existing,
  unrelated exposure to review: an **on** non-user Connection is usable by any Lark person the Channel admits
  (`allowlist`/`everyone`) and by unattended Routines; writes ask, reads do not.
- Migration: none for rule 1 and 4; rule 2 changes the insert path only (`SaveServiceConnection` knows the kind) plus a
  client-API field and the connect UI. Needs `connections.chats` insert, not a backfill.
- Open question for the owner: does the switch start on for his own accounts only (rules 1 to 3), or for every kind?
- Not verified: whether Bot-created Runs count as `byCoordinator` (`agents.go:361`, `CoordinatorTokenID.Valid`); that
  main Hypo's `Limited` is false in production (taken from the task text); Open WebUI, LibreChat, Dify and OpenClaw
  re-connect behaviour; Omnigent's gmail send default (from the 2026-11-10 note); whether the inbox secretary's own chat
  reads need the switch (`clientapi/inboxchats.go:44-60` lists device Connections without checking `Chats`; its agent
  tools still pass `MayUse`). Closed products' defaults are not stated in the docs read.
