# Control plane, security, and boundaries

`cmd/hypomnema` runs the control plane (`serve`), database migrations (`migrate`), read-only diagnostics (`doctor`),
owner server commands, and the client CLI (`internal/controlplane/clientcli`).

## Root package vs feature packages

- **`internal/controlplane` only assembles and holds server-side owner commands.** `serve` wiring, cross-package
  adapters (notably passing vault values into features), and direct-DB owner commands live in the root package.
- **Feature logic owns its own package.** Domain behavior (routing rules, upstream API calls, policy evaluation) belongs
  in its feature package (`modelgateway`, `subscription`, `inbox`, `speech`, `githubapp`, `machines`, `browser`,
  `websearch`, `videos`, etc.), separate from its `*store` package under `orchestration/`.

## Trust boundaries and authentication

- **Localhost is not a trust boundary.** Because Bots run shell commands on the control plane host, every local HTTP
  surface (client API, agent API, model gateway) requires bearer authentication (`bearertoken`).
- **Separate OS users.** The control plane and vault run as their own OS user (with the SQLite file mode `0600`). Bots
  run as user `coordinator` via scoped `sudoers` launchers (`deploy/coordinator/`), never sharing the control plane's
  environment or vault root key.
- **Distinct token scopes.** Owner tokens, coordinator tokens, per-chat pi tokens, per-Dispatch keys, and node tokens
  have distinct privileges checked in Go behind `clientapi`, `agentapi`, and `nodeapi`. Only the owner's token can read
  or answer an Approval or Gate.
- **Profiling stays isolated.** `HYPOMNEMA_PPROF_ADDR` serves `/debug/pprof/` on a separate loopback-only listener and
  mux, never on `HYPOMNEMA_HTTP_ADDR`.
- **Contract-first client API.** `api/openapi.yaml` is the source of truth for `clientapi` (`oapi-codegen`),
  `clientcli`, and `web/` (`@hey-api/openapi-ts`). Every owner/coordinator operation added to the client API gets a
  `hypomnema` CLI command in the same change.

## Vault, secrets, and masking

- **Envelope encryption (`internal/controlplane/vault`).** Each secret version is encrypted with its own data key
  wrapped by a root key selected by ID from `HYPOMNEMA_VAULT_KEYS` (bound to the secret's identity as associated data).
  Vault crypto uses only Go stdlib and `x/crypto` and never moves to `internal/shared`.
- **Vault values stay inside (`vault_values_stay_inside`).** `clientapi`, `agentapi`, `coordinator`, and `orchestration`
  do not open the vault directly; the root `controlplane` package wires narrow adapters that hand features only what
  they need.
- **Agent vault reads are audited and masked.** Every Bot and worker may read vault secrets through its secret tool or
  `hypomnema secret` ([ADR](../decisions/2026-12-03-agents-read-the-vault.md)); coordinator tokens and nodes may not.
  Every read is recorded, and `internal/controlplane/secretmask` masks read values as `***` across kept chat messages,
  transcripts, live frames, and logs. Never log or commit secret values.

## Service proxy, Integrations, and agent tools

- **One MCP tool surface (`internal/shared/toolsmcp` + `internal/controlplane/agentapi`).** Agent capabilities are
  defined once in the control plane and exposed to every agent runtime (pi, Claude Code, Codex, ACP) over Hypomnema's
  stdio MCP server ([ADR](../decisions/2026-11-15-one-tool-for-every-agent.md)).
- **Service proxy (`internal/controlplane/serviceproxy`).** For Integrations (`google`, `lark`, `superset`, `aws`,
  remote MCP), tools hold placeholders and call through the service proxy, which evaluates policies (`ALLOW`, `DENY`,
  `ASK` — fail closed) in Go and attaches the account's real token upstream
  ([ADR](../decisions/2026-11-11-service-proxy-in-the-control-plane.md)).
- **A Bot's `gh` goes through the proxy.** A Bot's pi runs `gh` with a placeholder token; the proxy adds the
  `github.com` Connection's token, or the GitHub App's installation token for a request that names a repository the App
  covers (`serviceproxy/github_app.go`). A Bot whose scope of a `github.com` Connection names repositories
  (`ConnectionScope.Repositories`, set by the owner only: `hypomnema bots set --github-repos default=o/a`) gets, for
  every request, a token of the App limited to them (`repository_ids`, the App's own permissions,
  `githubapp.App.TokenOfRepos`), cached until 15 minutes before its hour ends. A repository the App does not cover, or
  repositories of several installations, refuse the request naming the repository; it never falls back to the
  Connection's token (issue #2237). Bots have no git on github.com; workers get theirs below.
- **Git hosts bypass the proxy.** Git tokens (or short-lived GitHub App installation tokens from `githubapp`) are
  scoped to the Dispatch's repositories without merge rights and passed to the worker environment; git traffic is not
  proxied ([ADR](../decisions/2026-11-13-worker-credentials-in-the-environment.md)).
- **Remote MCP servers (`mcpclient`).** Outbound connections pass through SSRF/egress guards (`egress` / `safedial`)
  so untrusted tool endpoints cannot reach private or link-local addresses. OAuth sign-in discovery probes
  `server/discover` (`2026-07-28`), falls back on `400`/`404`/`405`/`406` to legacy `initialize` (`2025-11-25`, then
  without `Mcp-Protocol-Version`) — closing any opened `Mcp-Session-Id` with `DELETE` — and checks RFC 9728
  protected-resource metadata (deduplicated; bounded to at most 6 requests to the resource server for the whole
  discovery, 4 for the probe).

## Shared browser and egress gate

- **One shared headless Chrome (`internal/controlplane/browser`).** Agents share a pinned `agent-browser` + Chrome
  instance with per-agent sessions and idle cleanup. Control-plane-owned contexts (such as `muse`) stay separate from
  agent sessions.
- **Mandatory SOCKS5 egress gate (`browser/egress`).** Chrome routes all traffic through an in-process SOCKS5 proxy that
  enforces address classes and the owner's allowlist, preventing SSRF into localhost, tailnet, or cloud metadata
  endpoints. `websearch` page fetches apply the same address rules and mark external content as untrusted.

## Operations and self-update

- **`hypomnema doctor` is the live source of truth.** Never trust static docs for deployed versions, nodes, or
  readiness; run `hypomnema doctor [--json]` (`internal/controlplane/doctor`) on the control plane host.
- **Self-update (`internal/controlplane/selfupdate`).** Replaces the binary from verified SHA-256 release manifests
  (`internal/shared/release`), runs migrations, and rolls back on failure.
