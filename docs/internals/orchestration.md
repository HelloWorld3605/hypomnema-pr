# Orchestration

`internal/controlplane/orchestration` is the sole writer of orchestration state: Runs, Tasks, Dispatches,
Conversations, questions/Gates, events, nodes, accounts, machine providers, skills, and the scheduler. It runs no
worker itself.

## Single writer and store split

- **One SQLite writer (`_txlock=immediate`).** The control plane is one process with one SQLite connection opened
  through `internal/shared/sqlite`. Every write transaction takes the write lock at `BEGIN IMMEDIATE`, so concurrent
  claimers cannot both win without row locks. Read-only queries may use the read pool (`read_pool_test.go`), never
  mutating state.
- **Facade over domain stores.** A domain whose writes do not span other tables lives in its own `*store` package under
  `internal/controlplane/orchestration/` (`alertingstore`, `channelstore`, `githubstore`, `inboxstore`, `meetingstore`,
  `memorystore`, `profilestore`, `routinestore`, `userstore`) and is reached through accessors on
  `orchestration.Service`.
- **Store import invariant.** Store packages import generated sqlc queries, `internal/storeutil`, and `storeerr`, never
  the `orchestration` root (the compiler rejects the cycle). Any write that spans domains stays in the root, opens one
  transaction, and calls each store's `*Tx` methods; `*Tx` methods never start a transaction themselves.
- **Memory entry dates are the store's, not the text's.** Each `MEMORY.md`/`USER.md` line's last write is kept beside
  the text (`memorystore.Stamp`/`Dated`); a write dates only the lines it adds or changes, and a line from before dates
  were kept stays undated rather than taking the memory's `updated_at`, which would make a stale fact look fresh
  (#2176; Claude Code's memory-file timestamps, `CHANGELOG.md:10696`). Prompts show the day; `view` and `old_str` never.
- **Generated SQL stays inside its owner.** `.golangci.yml` `depguard` restricts sqlc packages to their owning store and
  `database/sql` to packages that own tables.

## Determinism and state transitions

- **No wall clock or `math/rand` in `orchestration`.** A clock is injected so lease, timeout, and cooldown tests are
  exact (`forbidigo` / `depguard` enforce this).
- **Guarded transitions from one table.** Allowed status changes for Runs, Tasks, and Dispatches live in
  `transitions.go`. Every status write is a guarded `UPDATE ... WHERE id = ? AND state IN (...)` that must affect
  exactly one row or return a conflict.
- **Unknown is a state.** `unknown` and `stop_unknown` exist wherever an outcome cannot be proven; silence or a timeout
  never proves a worker exited.
- **Failure propagates.** Failing or canceling a Task marks its dependents `blocked` with a reason. Retry chains track
  failure counts, and loop/circuit guards (`loopguard.go`, `rate_limit_chain.go`) stop runaway retries.

## Fencing, leases, and idempotency

- **Epoch compare-and-swap.** Every Dispatch carries an `epoch`. Node writes are compare-and-swap on
  `(dispatch_id, epoch, state)` so a stale node or reconnected old lease cannot overwrite newer state.
- **Transcript exception.** Transcript items are accepted from the Dispatch's node at any epoch and in any state because
  trailing journal lines arrive after settlement. Items are keyed by journal line number and mutate no orchestration
  state; duplicate line numbers are ignored.
- **Leases and reaping.** Claiming a Dispatch takes a lease renewed by heartbeats. A reaper expires stale leases and
  transitions lost Dispatches to unknown states rather than assuming exit.
- **Idempotency receipts.** Mutations from clients, channels, or nodes carry a request key stored with a payload hash.
  Reusing a key with a different payload is rejected; repeating the same payload returns the stored outcome instead of
  re-running the mutation.
- **Replay policy for external effects.** Side effects outside the control plane (push, PR creation, external messages)
  are classified `safe` or `never`. Intent is committed before the effect and outcome after; an interrupted `never`
  effect is never auto-replayed — the coordinator gets a recovery note and reconciles against the external system.

## Events, wake-ups, and scheduling

- **Transactional event log.** Domain events (`events.go`) carry identifiers only and are written in the same
  transaction as the state change (`storeutil` signals readers only after commit). Listeners run post-commit, must be
  idempotent, and must not depend on delivery order. Never request a reply through an event.
- **SSE resumability.** Client streams read the event log and resume from `Last-Event-ID`.
- **Chat wake-ups.** Run/Task/Inbox/Alerting events enqueue wake-ups (`chatqueue.go`, `alertingwake.go`, `inboxwake.go`)
  that trigger the Bot's coordinator turn without blocking the originating transaction.
- **Run custody and moved-Runs notices.** When Set as main chat changes a Bot's `main_chat` (`chats.go`,
  `run_custody.go`, #1169, #2156), open Runs bound to the former main chat move to the new main chat and emit wake
  notices in both chats. Stored `text` keeps Run/chat IDs and CLI instructions for `pi`, while `display_text` holds
  plain copy with no internal IDs; `clientapi/chat_notice.go` prefers `display_text` when set and falls back to
  `humanizeSystemWakeNotice` for pre-migration rows whose `display_text` is `NULL`.
- **Placement and role routing.** `scheduler.go`, `placement.go`, and `role_routing.go` match ready Tasks to eligible,
  non-drained nodes with fresh disk/resource samples, respecting profile fallbacks, account cooldowns, and concurrency
  limits. Each role chain entry runs with its own effort, else its role's default, checked against what its runtime
  and model take when the routing is applied and lowered to the nearest level they take when it runs
  (`profilestore/role_effort.go`, issue #2155; [role routing](../role-routing.md)).
- **Migrations.** Add migrations with `make migration-create NAME=...` (timestamped so parallel branches never collide)
  and run `make migration-fix` right before merge. Never edit a numbered migration already on `main`; CI enforces both
  rules.

## Testing trap

- Tests that need a migrated SQLite DB should use `internal/shared/sqlite/sqlitetest` (`sqlitetest.Open` clones a
  once-migrated DB with `synchronous=OFF`; `Chain` caches intermediate versions for migration tests). Keep `sqlite.Open`
  (`synchronous=FULL`) for durability, crash-recovery, rollback, and multi-process tests.
