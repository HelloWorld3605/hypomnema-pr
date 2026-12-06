# Hypomnema architecture

This page is the high-level system map of what exists today. Planned work lives in GitHub issues; target intent lives in
[docs/vision.md](docs/vision.md); shared vocabulary lives in [docs/glossary.md](docs/glossary.md). Domain invariants
and traps live in `docs/internals/` (linked below) — do not append PR summaries, field catalogs, endpoint lists, or
migration numbers here ([conventions](docs/conventions.md#comments-and-internal-docs)).

## System overview

Hypomnema ships two Go binaries ([ADR](docs/decisions/2026-11-07-two-deployables.md)): the **control plane**
(`cmd/hypomnema`) and the **node daemon** (`cmd/hypomnema-node`).

```mermaid
flowchart TB
    OW["Owner: web client, hypomnema CLI, Orca plugin"]
    LK["Channels (Lark, the bot's own WhatsApp numbers) & Linked Messaging (WhatsApp, Zalo, Telegram)"]
    subgraph CP["cmd/hypomnema serve — control plane"]
        CAPI["client API & embedded SPA<br/>clientapi, webui"]
        CH["Channels & Messaging<br/>channels, messaging, inbox"]
        ORC["Orchestration & scheduler<br/>orchestration (+ *store)"]
        CO["Coordinator supervisor<br/>coordinator, routines"]
        AAPI["Agent API & MCP<br/>agentapi, browser"]
        GW["Model gateway, Search, Speech<br/>modelgateway, websearch, speech"]
        SP["Service proxy & Integrations<br/>serviceproxy, integration"]
        DB[("SQLite DB<br/>shared/sqlite + vault")]
    end
    BOT["Bot: pi --mode rpc in bubblewrap<br/>OS user: coordinator"]
    subgraph ND["cmd/hypomnema-node run — each node"]
        D["Daemon & outbox<br/>node/daemon, node/statedb"]
        W["Workers under shim<br/>Claude Code, Codex, ACP (omp, opencode, agy)"]
    end
    PROV["Subscriptions & model providers"]
    EXT["Google, Lark, Superset, AWS, GitHub, remote MCP"]

    OW -- "/api/v1 + SSE" --> CAPI
    LK <--> CH
    CAPI --> ORC
    CH --> ORC
    ORC --> DB
    ORC -- "chats & wake-ups" --> CO
    CO -- "JSONL RPC" --> BOT
    BOT -- "hypomnema CLI / MCP" --> CAPI
    BOT -- "MCP tools" --> AAPI
    BOT -- "/v1 (chat key)" --> GW
    D <-- "/node/v1 WebSocket" --> ORC
    D --> W
    W -- "hypomnema-node mcp" --> AAPI
    W -- "/v1 (Dispatch key)" --> GW
    AAPI --> SP --> EXT
    GW --> PROV
```

## Ownership and trust boundaries

1. **Two deployables (`make deps-check`, `make cross-build-check`).** `internal/controlplane` and `internal/node` each
   import only themselves and `internal/shared`. The node never links control-plane or web code and cross-compiles for
   Linux, macOS, and Windows. `internal/e2e` is test-only and is the sole package importing both trees.
2. **Single SQLite writer.** `internal/controlplane/orchestration` owns orchestration state in one SQLite database opened
   with `_txlock=immediate` ([ADR](docs/decisions/2026-11-07-sqlite.md)). Non-overlapping domains live in `*store`
   subpackages behind `orchestration.Service` and never import the orchestration root.
3. **Assembly root vs feature packages.** `internal/controlplane` only wires `serve`, adapts vault values into features,
   and hosts server-side owner commands. Feature logic lives in its own package (`modelgateway`, `subscription`,
   `serviceproxy`, `channels`, `inbox`, `meetings`, `videos`, `browser`, etc.).
4. **Separate OS users and authenticated localhost.** The control plane and vault run as their own OS user (`0600` DB);
   Bots (`pi`) run as OS user `coordinator` inside bubblewrap via scoped `sudoers` launchers; workers run on dedicated
   node hosts without sudo. Every local HTTP surface requires bearer authentication.
5. **Secrets and policy.** Vault crypto stays in `controlplane/vault` (`vault_values_stay_inside`). Subscription
   credentials never leave the control plane; workers and Bots reach models via virtual keys on `modelgateway`.
   Integration tools pass through `serviceproxy` (fail-closed `ALLOW`/`DENY`/`ASK`). A Bot limited to some GitHub
   repositories reaches GitHub only with a GitHub App token limited to them. Agent vault reads are audited and masked
   (`secretmask`).
6. **One MCP tool surface.** Agent capabilities are defined once in the control plane (`agentapi`) and served to every
   agent runtime through `internal/shared/toolsmcp` ([ADR](docs/decisions/2026-11-15-one-tool-for-every-agent.md)).

## Domain internals

Read the matching doc before changing code in that area:

| Domain | Document |
|---|---|
| Orchestration state machine, SQLite stores, fencing, events, scheduler | [docs/internals/orchestration.md](docs/internals/orchestration.md) |
| Control plane wiring, auth, vault, service proxy, browser egress, doctor | [docs/internals/controlplane.md](docs/internals/controlplane.md) |
| Model gateway, virtual keys, subscription adapters, cooling, pricing, [Usage page & effort](docs/internals/model-gateway.md#usage-ledger-and-pricing) | [docs/internals/model-gateway.md](docs/internals/model-gateway.md) |
| Node daemon, shim survival, cgroup v2 memory ceiling, disk & worktree policy | [docs/internals/node-and-disk.md](docs/internals/node-and-disk.md) |
| Coordinator (`pi`), Channels (Lark, WhatsApp), linked messaging, Inbox, Routines, media | [docs/internals/messaging-and-bots.md](docs/internals/messaging-and-bots.md) |
| Web SPA, OpenAPI codegen, shadcn/lint boundaries, Orca plugin | [docs/internals/web-client.md](docs/internals/web-client.md) |

## Codebase layout

```text
cmd/hypomnema             Control plane server, migrations, doctor, owner commands, client CLI
cmd/hypomnema-node        Node daemon, installer, shim, worker MCP server, git/tool launchers
api/                      Contract-first OpenAPI spec (openapi.yaml) and oapi-codegen config
internal/controlplane/    Root assembly + flat feature packages (orchestration, vault, modelgateway,
                          clientapi, nodeapi, agentapi, serviceproxy, coordinator, channels,
                          messaging, inbox, routines, browser, websearch, meetings, videos, ...)
internal/node/            Daemon, shim, runner/runtimes (claude, codex, acp, agy), statedb,
                          worktree, diskguard, memlimit, tempns, workertools, bridge, agentcli
internal/shared/          Small cross-binary packages: platform, sqlite, nodeproto, toolsmcp,
                          agenttool, githost, skillpack, artifactpack, release, workspacefs, ...
internal/e2e/             Test-only control-plane + node integration suite
web/                      Embedded React/Vite/TanStack SPA (web/embed.go: Chats, Grid, Inbox, Models & Usage,
                          Settings) + Playwright tests
orca/                     Standalone Orca plugin following /events/stream and /questions
deploy/                   Control plane, coordinator (bubblewrap/sudoers), worker, and profile setup
```

## Where it runs

Do not rely on static docs for deployed state — run `hypomnema doctor` (or `hypomnema doctor --json`) on the control
plane host to inspect live readiness, versions, coordinator sync, nodes, connections, and open alerts.

- **Control plane:** runs on host `zm` under systemd (`hypomnema-cp.service`, updated by `hypomnema-update.timer`),
  published via Nginx Proxy Manager (`https://hypomnema.vadan.app`) and on the owner's Tailscale tailnet.
- **Worker nodes:** run `hypomnema-node` as a user systemd/launchd service on tailnet machines and EC2 instances
  provisioned by `internal/controlplane/machines` (`aws`), connecting outbound to the control plane's public URL.

## Verification

- **Go static & unit checks:** `make verify` runs `verify-static` (`tidy-check`, `lint`, `deps-check` +
  `cross-build-check`, `sqlc-check`, `openapi-check`, `migration-check`, `goose-version-check`), unit tests, and race
  tests. Before pushing, run `make verify-static` and `go test` on changed packages only.
- **Web checks:** `make web-check` (oxlint + `@shadcn/lint`, knip, oxfmt, `tsc -b`, vitest) and `make web-e2e`
  (Playwright desktop + phone against preview and embedded control plane). Before pushing, run `vitest related`,
  `typecheck`, and `lint` on changed files.
- **CI details:** see [docs/ci.md](docs/ci.md) for `Required` checks, Race shards, and release gates.
