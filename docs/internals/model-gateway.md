# Model gateway

`internal/controlplane/modelgateway` is the control plane's unified model gateway ([ADR](../decisions/2026-11-10-model-gateway.md)).
It is the sole reader and writer of the `gateway_*` tables and serves OpenAI-compatible (`/v1/chat/completions`,
`/v1/responses`), Anthropic-compatible (`/v1/messages`), image, audio, and web-search capabilities behind virtual keys.

## Ownership and credential boundary

- **Subscription credentials never leave the control plane.** OAuth and subscription tokens (Claude, Codex, Antigravity)
  live in `vault` and are refreshed by `internal/controlplane/subscription`. Workers and Bots never receive raw
  subscription tokens; they call the gateway with a scoped virtual key (a Dispatch key or a chat's pi key).
- **Claude Code workers run through the gateway only.** Claude Code workers do not receive raw Claude subscription
  credentials on a node ([ADR](../decisions/2026-11-14-claude-code-workers-only-through-the-gateway.md)).
- **Virtual keys are hashed and scoped.** Keys are stored as hashes (`bearertoken`), bound to allowed model names (or
  `*`), optional expiry, and limits (`key_limits.go`, `key_routing.go`). Undeclared model names are refused.

## Routing, adapters, and translation

- **Ordered target lists.** Each public model name maps to an ordered list of `(provider, upstream_model)` targets.
  Adapters translate between wire formats without leaking vendor quirks into callers:
  - `modelgateway/claude`: Claude subscription and Anthropic Messages format.
  - `modelgateway/codex`, `modelgateway/codexmodels`, `modelgateway/responseschat`: Codex subscription and Responses API
    translation.
  - `modelgateway/antigravity`, `internal/controlplane/cloudcode`, `agy_adapter.go`: Antigravity / Cloud Code format,
    schema cleaning, quota-group tracking (`antigravity_quota_group.go`), and 429 guards.
  - `modelgateway/opencodefree`, `opencode_adapter.go`, `qoder_adapter.go`, `anthropic_compatible.go`: OpenAI- and
    Anthropic-compatible providers.
- **Sticky fallback and circuit breaking.** When a target hits rate limits, transient transport failures, or quota
  exhaustion, `cooling.go`, `modelbreaker.go`, and `fallback_sticky.go` cool the failing account/target and fall back to
  the next eligible target while preserving sticky routing for healthy streams.
- **SSRF protection on compatible providers.** Custom OpenAI-/Anthropic-compatible provider base URLs pass through
  `compatible_ssrf.go` and `egress.go` so user-configured providers cannot target loopback or private networks unless
  explicitly permitted.

## Error classification and invariants

- **Context-window vs rate-limit errors.** `internal/shared/contextwindow` and `context_guard.go` detect prompt-too-long
  errors consistently across gateway adapters and node runtimes so callers compact or fail fast instead of burning
  fallback targets or retries.
- **Reset-wait parsing.** `internal/shared/resetwait` parses provider `"Resets in ..."` notices identically on the
  gateway and on nodes (`agy`) so cooldown windows match vendor reset times.
- **Client cancellation is not an upstream fault.** `caller_left.go` distinguishes caller disconnects from upstream
  failures so an aborted client request does not trip circuit breakers or cool a healthy account.
- **Account refusal and verification.** `claude_refused.go` and orchestration's `account_refused.go` /
  `account_verification.go` isolate policy refusals and account-level blocks from transient errors so bad accounts are
  taken out of rotation instead of retried in a loop.

## Usage ledger and pricing

- **Per-key metering and By Task aggregation.** Every attempt and completed call (chat, responses, messages, images,
  audio, web search) is recorded in the usage ledger (`usage.go`, `usage_ledger.go`, `metered_*.go`) against the calling
  key, Dispatch, or chat. The By Task view (`clientapi/gateway_usage.go`, `usage_report.go`, `ListUsageByTask`)
  aggregates both `gateway` and `worker` sources per Dispatch or Bot chat over the retained 31-day window using the
  `gateway_usage_created` index. Keys of chats deleted before migration `00261_gateway_keys_deleted_chat_id.sql` have
  `deleted_chat_id = NULL` and are intentionally left unbackfilled (each chat key carries its own random `chat-*` name
  from `AddChatKeyUnder`, not the chat ID), aging out with the 31-day retention window.
- **Generated price book (`modelgateway/prices`).** Model pricing, context windows, output limits, and capabilities come
  from `models.dev` via the generator under `prices/gen/`. Do not hand-edit generated price tables.
- **Effort of a request (issue #2174).** `gateway_usage.effort` (nullable, no backfill) and `gateway_usage_daily.effort`
  (empty string for rows without one) hold the level an Antigravity variant's name states (which wins over any body
  field; `prices.AntigravityVariant`, shared with role routing, strips any `provider/` prefix and matches `-low`,
  `-medium`, `-high` or `-xhigh` for `antigravity_subscription`), else the effort the request body asked for
  (`reasoning_effort`, `reasoning.effort`, `output_config.effort`; `effort.go`). Rows keep the full upstream id. The
  Usage page groups the model breakdown by base model (`base`, `effort` on each by-model group, one group per model and
  effort in every period including 90d/12m), expands to the per-effort split, and shows a dash for no effort; filters
  still take the full id.
