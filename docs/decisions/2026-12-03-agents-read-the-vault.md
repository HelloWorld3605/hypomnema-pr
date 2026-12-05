# Every Bot and worker reads the vault's secrets, each read recorded and masked

Date: 2026-12-03. Status: accepted by the owner on 2026-12-03 (issue
[#1785](https://github.com/kl3inIT/hypomnema/issues/1785), his decision in the issue's comment); implemented with
it. Supersedes the rule "an agent's token never may" of [2026-11-10](2026-11-10-owner-reads-secret-values.md); the
rest of that record (the owner reads a value one at a time, recorded) stands.

## Context

A worker of the VMAP Bot stopped because it needed the API key of a model the owner keeps in the vault as
`vmap-llm-nonprod`, and no agent could read a vault secret. Connections and the model gateway cover a service's
token and a model's key; any other key (a service's API key, a test endpoint's, a password) could not reach a Run.
The owner decided: "chỉ cần trong vault là các bot phải lấy được mà dùng"; "cứ đưa cho bot đi": every secret in the
vault, the sudo passwords included, is for every Bot (the main Bot too) and every worker, with no grant per Run or
per secret.

## Decision

- **Every Bot and worker reads every secret.** `secret_list` names the vault's secrets (never a value) and
  `secret_read` gives one's value, as tools of the control plane's (agentapi) a Bot's pi and a worker reach like
  their other tools; `hypomnema secret list|get|run` does the same for a script: `get` prints the value, as Coder's
  `coder external-auth access-token` does, and `run <name> --env VAR -- <command>` gives it to one command's
  environment, as GitHub Actions' `env:`, Coder's workspace secrets and Omnara's `secret_env` do. A worker's
  `hypomnema` is on its PATH with its Dispatch's key. The owner's tools get them too. The coordinator token, a
  Routine's script and a Routine's read run do not: they have no agent tools, and a read run reaches nothing outside.
- **Each read is recorded before the value is returned**: the secret, who (owner, host, Bot or Dispatch), the chat,
  or the Dispatch and its Run, and when; never the value (`secret_reads`). The owner lists them
  (`GET /secret-reads`, `hypomnema secret reads`).
- **A read value is masked as `***`** wherever the control plane keeps or shows agents' output: chat messages and
  the live frames of a Bot's turn, the owner's queued messages, a background command's wake-up, an artifact (opaque
  files and paths containing a registered value are refused when masking is active), a node's reports and transcript
  items (so a worker's questions,
  results and the events made from them), the memory a tool writes, every tool's answer but `secret_read`'s own, and
  the control plane's log. The rules are GitHub Actions' runner's: any non-empty value and each of its lines,
  trimmed, however short, with their JSON and URL forms; overlaps become one mask. Streamed text is held back until a
  value cannot be split across pieces, and text is masked before it is cut. A value is registered when it is read,
  before it is answered, and again from the record (the version read) when the control plane starts.
- **A Bot's Pi keeps redacted messages in its session file** (`pi-secret-mask.mts`). The control plane redacts the
  submitted content without returning any stored vault value. Pi writes the replacement from `message_end` and
  can use the original from its process memory during that turn. Pi's `context` hook transforms a request copy,
  as OpenClaw substitutes sentinels just before a request (`docs/gateway/secrets/runtime-model.md:42-49`).
- Telegram's two application credentials are readable by Bots and workers through `secret_read` like every other
  secret, and masked like it (owner, 2026-12-03). Only the owner's reveal path (the Vault API's `/value` and
  `secrets show`) and the Settings card keep them write-only, as issue #1380 made them. Connections and the model gateway use their secrets as before.

## Alternatives considered

- **A generic "API key" Connection the proxy injects, so the agent never holds the value** (OpenClaw's secret
  egress proxy, Infisical Agent Vault). Safer, but every key needs a host binding and a tool that goes through the
  proxy; the owner chose that agents simply get the value.
- **A grant per Run or per secret** (Omnara's grants to projects, GitHub's environment secrets). The owner chose no
  grant.
- **Mask every vault value everywhere, read or not.** The vault also keeps share links' tokens and owner-made
  gateway keys, which chats show on purpose; masking them would break those links. Every reference registers a value
  when it is used (runner, OpenClaw, Hermes), so this does too.

## Consequences

- An agent can print, send or keep a value it read; masking hides it only in what the control plane keeps and
  shows. Transformations for which no form is registered, such as arbitrary encodings, can pass exact-value
  masking, as GitHub warns of its own ("automatic redaction is not guaranteed"). The tool guidance tells agents
  never to paste a value into a message, an issue, a commit, a pull request, a file in a repository or a memory,
  and to prefer the gateway or a Connection where one does the job.
- Worker-side session files are on their nodes. The background launcher still captures raw stdout in its
  private job file. The control plane redacts the wake saved to chat.
- A short value is masked everywhere it appears, as the runner masks it: a one-letter value makes chats and logs hard
  to read, which GitHub's documentation warns of (`actions/toolkit docs/commands.md:66`).
- **Retention (owner, 2026-12-03).** Deleting a secret or pruning spent versions in a token refresh retires
  any version referenced by a surviving output context. Vault KV v2 separates soft deletion from destruction
  (`path_data.go:227-244,776-802`, `path_destroy.go:77-105`). Hypomnema keeps the same encrypted envelope
  for startup masking and rewrap. It destroys the retired envelope when no referring chat or Dispatch still
  holds output or can produce output within the transcript retention window. Durable Dispatch results,
  questions, effects and activity can outlive raw items. The lifetime rule follows the owner's decision in
  place of Vault's default maximum of 10 versions (`backend.go:39`). The audit stores the version ID.
  GitHub Actions' runner supplies the output masking rules.

## Sources

- [Vault KV v2](https://developer.hashicorp.com/vault/api-docs/secret/kv/kv-v2), and
  [vault-plugin-secrets-kv at 17e189d6](https://github.com/hashicorp/vault-plugin-secrets-kv/tree/17e189d6f8169d2422ee6af067858d9aff4889ce)
  for soft delete, versioning and destruction.
- GitHub Actions: `actions/runner` `src/Sdk/DTLogging/Logging/SecretMasker.cs:78-300` (values, positions merged,
  `***`), `src/Runner.Worker/Worker.cs:150-205` (secrets and each of their lines added before the job),
  `src/Runner.Worker/ActionCommandManager.cs:420-450` (`add-mask`, multi-line), `src/Runner.Common/HostContext.cs:103-113`
  (JSON, URI and other encoders); `actions/toolkit` `docs/commands.md:37-67`.
- OpenClaw: `src/logging/secret-redaction-registry.ts:6-60` (exact values, at least 6 characters, raw, JSON and URL
  forms, memory only); `docs/gateway/secrets/secret-store-and-egress.md:16-23` (agent-readable `env` entries given
  as plaintext; protected secrets through the egress proxy).
- Hermes: `agent/redact_secret_sources.py:1-40,139-150` (values registered when applied, floor 8, 4 for a known
  credential such as the sudo password), `agent/tool_dispatch_helpers.py:420-451` (a tool's result scrubbed),
  `terminal_backends/env_passthrough.py` (a skill's declared variables passed to its commands).
- Coder: `cli/externalauth.go:35-125` (`access-token` printed on stdout), `agent/agent.go:1586-1601` (user secrets as
  a session's environment), `coderd/usersecrets.go:150-160` (audit of a secret's changes, not of its reads).
- Omnara: `docs/organization/secrets.mdx:12-98` (values never returned; `secret_env` resolved at process launch),
  `docs/machines/connect.mdx:51`.
