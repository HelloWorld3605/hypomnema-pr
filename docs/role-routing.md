# Worker role routing

The [default mapping](../internal/controlplane/orchestration/profilestore/role_routing.yaml) selects ordered runtime and model
entries for a worker role and Task kind. `hypomnema roles routing` prints the effective YAML. The owner can
replace it with `hypomnema roles routing-apply <file>`: every entry is validated against the provider's model
catalog before the whole mapping is stored. The built-in mapping can refer to models that a server has not yet
discovered; an unavailable model is reported on the Task, not silently substituted.

Each entry may name the effort it runs with (issue #2155), as every rung of an oh-my-opencode chain names its own
reasoning level:

```yaml
architect:
  broad:
    - {runtime: claude, provider: claude-subscription, model: claude-fable-5-2, effort: xhigh}
    - {runtime: claude, provider: claude-subscription, model: claude-opus-5-5, effort: max}
```

An entry without `effort` takes its role's default: architect and reviewer `xhigh`, implementer `medium` (broad and
narrow), explorer `low`, and every role's `quick` chain `low`. So a mapping written before entries had efforts still
applies. `routing-apply` refuses an effort the entry's runtime or model does not take (Codex has nothing above
`xhigh`; agy and opencode are given no effort; a model's levels come from models.dev) and names the levels it takes.
An Antigravity variant (`gemini-4-neon-low|medium|high|xhigh`) states its own level, so its entry runs at that level
and an `effort` that disagrees is refused. When a Task runs, the effort is lowered to the nearest level the entry
takes, or none when it takes none at or below it; a Task that names its own effort still overrides the entry's.
`hypomnema roles routing --chains` and the Agents page show the effort beside each model.

While trying omp, Sonnet leads the `quick` implementer and explorer chains. For the owner's trial, run three to
five explicitly pinned omp/DeepSeek Tasks with these roles before moving it to the head. If the provider no longer
offers a model, or no worker advertises the runtime, leave that entry unavailable and report the reason. The
model catalog, not the mapping, says which models a provider can serve.
When an OpenCode Go key uses up its allowance, only its paid models wait: Go's free models are still served, so a
free Go model in a chain stays usable (issue #1424). A refused key still makes every Go entry wait.
A Task held on a later entry goes back to an earlier entry once that one is free, unless a model of its later
entry already answered it (issue #1424): the gateway refusing it before any model answered is not work done.
A change applied with `routing-apply` reaches the Tasks already waiting (issue #1446). A Task no model answered in
its open Conversation, and for which no request to a service was approved, is placed by the new chain, from its entry found by its runtime, provider and model, or
from the first entry when the new chain has it no more. A Task a model answered keeps that model; when its limit
is used up and it may be handed off, it goes to an entry after its own in the new chain that has not answered it.
Many Tasks moved to a newly added entry ask it one at a time until it answers. No running Dispatch is stopped, and
each Dispatch keeps the chain it ran with, so `roles metrics` counts every attempt under the entry it ran.

The reviewer's chain must name at least two vendors and none of unknown vendor (`profilestore.ModelVendor`, by the
model's name: OpenAI `gpt-`, Anthropic `claude-`, DeepSeek `deepseek-`, Z.ai `glm-`, Tencent `hy3`, `hy4`, `hy4-...`).
`opencode-go/hy4-flash-free` was the reviewer's last entry, so a used-up Codex and DeepSeek would not block a review
(owner, 2026-11-30, issue #1437). In the first trial round (#1425) Hy4 found none of the 8 known blockers. It was
removed on 2026-12-01: OpenCode Go no longer offers it (see the live mapping below).

A server's live mapping is its own configuration, kept in its database: read it with `hypomnema roles routing`.
This repository documents only the built-in mapping and how routing works.

`hypomnema roles metrics --json` reports two weeks of settled attempts, successes, failures and priced cost by
role, kind and chain position (with model and runtime, so a changed order does not conflate different models).
Use `--since` for a different period. Costs use the existing Dispatch usage ledger (#856), at API prices; entries
with unpriced usage are counted separately. A Dispatch without a chain entry ran with a legacy profile.
The commands were `hypomnema profiles routing`, `routing-apply` and `metrics` until 2026-11-28 (issue #1336); those
spellings still work for one release.

A profile that names its own runtime and model runs down a chain of its own when it has fallbacks (issue #1336):
its model first, then each `provider/model` of its `fallbacks`, on its own runtime, with its own effort. It is not
a role: its worker may write and publish on every model of that chain, where a routed `architect`, `explorer` or
`reviewer` is read-only. Until 2026-11-28 a profile's fallbacks named backup profiles; the migration gave each
version those profiles' models that the version's runtime can run, and nothing to a version with no model of its
own.

## Owner-confirmed cutover

Apart from the conversion of the profiles' fallbacks (issue #1336) and the rename of `planner` to `architect` (issue
#2065, migration `00256`), no migration modifies the existing worker profiles, Bots or stored memories. Migration
`00256` renames an existing `planner` profile, its version history, role routing key, Tasks, memories and Bot
allow-lists to `architect` while keeping its stored description and instructions verbatim; apply
[`deploy/profiles/architect.yaml`](../deploy/profiles/architect.yaml) (`hypomnema profiles apply
deploy/profiles/architect.yaml`) to replace the old `planner.yaml` prompt with the new whole-system architecture
prompt. Legacy profiles with a runtime continue to use that configuration. In a separate owner-approved step, check
active Tasks and the model catalog, export and reconcile the old profiles' memories into the corresponding roles, and
apply the four YAML files in [`deploy/profiles`](../deploy/profiles). These new versions omit runtime, model and
profile fallbacks. The role's memory is shared across its chain; previously started Dispatches keep their original
profile versions. Update the Bots' worker lists before retiring the old profiles. Keep the old profile versions for
their historical Tasks.

The Bot model changes also belong to that step. Use the existing `hypomnema bots set <bot> --provider <provider>
--model <model> --fallbacks <provider/model,...>` from #877, not the worker map:

| Bot | Primary | Ordered fallbacks |
| --- | --- | --- |
| Coordinator, VMAP, BeyondPilot | `claude-subscription/claude-opus-5-5` | `codex-subscription/gpt-6.2-sol`, `opencode-go/deepseek-v4.1-flash` |
| Both Đóng góp VMAP Bots | `codex-subscription/gpt-6.1-terra` | `claude-subscription/claude-sonnet-5-5`, `opencode-go/deepseek-v4.1-flash` |

The control plane names a chat from the first owner's message or file, without a model
(`internal/controlplane/orchestration/chats.go`, `titleOf`). The Bot uses its session model for compaction,
not a separate utility model: `internal/controlplane/coordinator/usage.go` sends pi's `compact` command, and pi
1.5.2 takes `this.model` in `packages/coding-agent/src/core/agent-session.ts:2923-2936,2987-2994`.

### Rolling back migration `00256`

To roll back migration `00256`, prefer restoring the `data/predeploy-*` database backup created by `hypomnema update`
before the upgrade (`internal/controlplane/selfupdate/update_unix.go`).

If rolling back in place with `goose down` past `00256` on a server that had a custom `architect` profile hard-deleted
before `00256` ran (while `planner` still existed), `00256`'s `Down` moves that deleted profile's historical
`architect` rows (`memories`, `memory_notes`, `setup_changes`, `bot_versions`, `bots.workers` and `tasks`) to
`planner` because the migration is immutable once released (issue #2097). Preserve those rows by capturing their keys
before `Down` (replacing `<upgrade_ts>` with the Unix timestamp when `00256` ran) and restoring them right after `Down`
reaches `00255`:

```sql
-- 1. Before `goose down` past 00256 (while planner_to_architect_migration still exists):
CREATE TABLE rollback_00256_custom_architect (
    kind TEXT NOT NULL,
    id   TEXT NOT NULL,
    PRIMARY KEY (kind, id)
) STRICT;

INSERT INTO rollback_00256_custom_architect (kind, id)
SELECT 'memory', 'agent' FROM memories
WHERE kind = 'agent' AND name = 'architect' AND updated_at < <upgrade_ts>
  AND NOT EXISTS (SELECT 1 FROM planner_to_architect_migration WHERE kind = 'memory' AND id = 'agent');

INSERT INTO rollback_00256_custom_architect (kind, id)
SELECT 'memory_note', path FROM memory_notes
WHERE kind = 'agent' AND name = 'architect' AND updated_at < <upgrade_ts>
  AND path NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'memory_note');

INSERT INTO rollback_00256_custom_architect (kind, id)
SELECT 'setup_change', id FROM setup_changes
WHERE kind = 'profile' AND name = 'architect' AND created_at < <upgrade_ts>
  AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'setup_change');

INSERT INTO rollback_00256_custom_architect (kind, id)
SELECT 'bot_version', id FROM bot_versions
WHERE created_at < <upgrade_ts>
  AND json_type(settings, '$.workers.names') = 'array'
  AND EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'architect')
  AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'bot_version');

INSERT INTO rollback_00256_custom_architect (kind, id)
SELECT 'bot_workers', id FROM bots
WHERE updated_at < <upgrade_ts>
  AND workers IS NOT NULL
  AND instr(',' || workers || ',', ',architect,') > 0
  AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'bot_workers');

INSERT INTO rollback_00256_custom_architect (kind, id)
SELECT 'task', id FROM tasks
WHERE profile = 'architect' AND created_at < <upgrade_ts>
  AND id NOT IN (SELECT id FROM planner_to_architect_migration WHERE kind = 'task');

-- 2. Run `goose down` to version 00255.

-- 3. After `goose down` reaches 00255, restore the recorded rows and drop the helper table:
UPDATE memories SET name = 'architect'
WHERE kind = 'agent' AND name = 'planner'
  AND EXISTS (SELECT 1 FROM rollback_00256_custom_architect WHERE kind = 'memory' AND id = 'agent')
  AND NOT EXISTS (SELECT 1 FROM memories WHERE kind = 'agent' AND name = 'architect');

UPDATE memory_notes SET name = 'architect'
WHERE kind = 'agent' AND name = 'planner'
  AND path IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'memory_note')
  AND NOT EXISTS (
      SELECT 1 FROM memory_notes m2
      WHERE m2.kind = 'agent' AND m2.name = 'architect' AND m2.path = memory_notes.path
  );

UPDATE setup_changes SET name = 'architect'
WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'setup_change');

UPDATE bot_versions
SET settings = json_set(settings, '$.workers.names', json((
    SELECT json_group_array(CASE WHEN value = 'planner' THEN 'architect' ELSE value END)
    FROM (SELECT value FROM json_each(bot_versions.settings, '$.workers.names') ORDER BY key)
)))
WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'bot_version')
  AND json_type(settings, '$.workers.names') = 'array'
  AND EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'planner')
  AND NOT EXISTS (SELECT 1 FROM json_each(bot_versions.settings, '$.workers.names') WHERE value = 'architect');

UPDATE bots
SET workers = substr(
    replace(',' || workers || ',', ',planner,', ',architect,'),
    2,
    length(replace(',' || workers || ',', ',planner,', ',architect,')) - 2
)
WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'bot_workers')
  AND workers IS NOT NULL
  AND instr(',' || workers || ',', ',planner,') > 0
  AND instr(',' || workers || ',', ',architect,') = 0;

UPDATE tasks SET profile = 'architect'
WHERE id IN (SELECT id FROM rollback_00256_custom_architect WHERE kind = 'task');

DROP TABLE rollback_00256_custom_architect;
```

## Prompt sources

Source comments in the profile samples, and the table below for the coordinator's skill, mark the rules adapted
from omp, Codex and Omnigent and the behavior learned from oh-my-opencode. The latter is cited for its approach, with original wording here, not redistributed prompt text.

- omp (`can1357/oh-my-pi` at `08cb444`), MIT: [license and copyright](../third_party/omp/LICENSE).
- Codex (`openai/codex` at `daa59eb`), Apache 2.0: OpenAI Codex, Copyright 2025 OpenAI.
- Omnigent (`omnigent-ai/omnigent` at `4cd6dc5`), Apache 2.0: Copyright 2026 Databricks, Inc. This software
  includes software developed at Databricks and its use is subject to the included
  [Apache 2.0 license](../third_party/openmausbot/LICENSE).
- oh-my-opencode (`code-yeongyu/oh-my-opencode` at `be84607`), Sustainable Use License 1.0: references to its
  plan-consultant, plan-reviewer and category rules identify the source of those ideas.
- Cursor's pstack and orchestrate plugins (`cursor/plugins` at `e58dd04`), MIT: pstack Copyright (c) 2026 Lauren
  Tan, orchestrate Copyright (c) 2026 Cursor. The reviewer's proof, evidence level and plan rules (issue #952) and what blocks
  (issue #1051) cite their verifier and review playbooks for the approach, in original wording here.

### Coordinator skill

The coordinator's skill files (`internal/controlplane/clientcli/skills/hypomnema-coordinator/`) are printed into
every coordinator turn that loads them, so they hold no source comments (issue #1051). Each rule's source is here,
keyed by the file, its section and the rule's first words. The reviewer's own rules and their sources are in
[`deploy/profiles/reviewer.yaml`](../deploy/profiles/reviewer.yaml).

| File | Section | Rule | From |
|---|---|---|---|
| `guide.md` | Coordinating Hypomnema workers | "In a Bot chat you coordinate a Run …" | Omnigent examples/polly/config.yaml:174-192; no reference for Hypomnema's Run, Task and branch names (owner, 2026-11-18) |
| `guide.md` | Coordinating Hypomnema workers | "Bots coordinate and do day-to-day work (messages, Lark …" | Omnigent examples/polly/config.yaml:174-192; no reference for the Bot's daily work (owner, 2026-11-18) |
| `guide.md` | Recipe | "A Run has one controller: the Bot of …" | One controller per Run: Orca orchestration-legacy-coordinator-authority.ts:39-91 (a5c191cc); OpenMausBot server/coordinator.ts:63-64 (71ada2b5); the hand-off path for the owner's session is inference the owner accepted (owner, 2026-11-20, issue #969) |
| `guide.md` | Recipe | "The file is `{"tasks": [{"ref": "api", "profile": "implementer" …" | omp packages/coding-agent/src/prompts/tools/task.md:28-57; no reference for Task JSON (owner, 2026-11-18) |
| `guide.md` | Recipe | "A Task whose worker turned auto-merge on has ended only once …" | pstack skills/poteto-mode/playbooks/shipping.md:8 ("a requested auto-merge is not a merge"; read the PR back for the result) (issue #1053) |
| `guide.md` | Recipe | "While the owner has yet to decide on …" | Hermes hermes_cli/kanban_db_graph.py:156 (the root wakes when all children complete) and kanban_db_workspace.py:419; Orca src/main/runtime/orchestration/db/worker-terminal/worker-terminal-user-keep.ts:140 (a finished orchestration worker closes by itself); t3code apps/server/src/cli/thread.ts:654 finishRun; owner, 2026-11-19, issue #904 |
| `guide.md` | Choosing a role and kind | "Read `hypomnema profiles list --json` to confirm the …" | omp packages/coding-agent/src/prompts/tools/task.md:28-33; no reference for the profile list (owner, 2026-11-18) |
| `guide.md` | Choosing a role and kind | "`implementer` investigates and edits in one Task. Set …" | omp packages/coding-agent/src/prompts/tools/task.md:31-33,45-57; Omnigent examples/polly/config.yaml:174-180; oh-my-opencode docs/guide/agent-model-matching.md:149-157 |
| `guide.md` | Choosing a role and kind | "`architect` designs across the whole system …" | oh-my-opencode docs/guide/overview.md:122, docs/guide/agent-model-matching.md:149; Claude Code's Plan agent (read-only software architect); plan-reviewer.ts:120-151 (issue #2065; owner, 2026-12-05) |
| `guide.md` | Choosing a role and kind | "`explorer` answers standalone questions when the relevant files …" | omp packages/coding-agent/src/prompts/tools/task.md:31-33; prompts/agents/scout.md:38-47 |
| `guide.md` | Choosing a role and kind | "`reviewer` checks from another vendor. `quick` needs green …" | Omnigent examples/polly/config.yaml:182-199; no reference for the quick exception (owner, 2026-11-18) |
| `guide.md`, `references/review.md` | Author Task succeeds and fix rounds | Request CodeRabbit for important pull requests within the shared hourly limit, and request eligible fix heads again; CodeRabbit never holds the review, which the control plane starts once the head is green, waiting at most 30 minutes for a CodeRabbit review in progress | Issue #1339, Design rows 1, 2, 3, 5 and 6, and CodeRabbit's [manual review command](https://docs.coderabbit.ai/guides/commands); issue #1801 (owner, 2026-12-03) |
| `guide.md` | Choosing a role and kind | "Never name a `runtime` or `model` unless the …" | omp packages/coding-agent/src/prompts/tools/task.md:60-78; no reference for same-worktree handoff (owner, 2026-11-18) |
| `guide.md` | Task specs | "Never put an explorer Task before an architect …" | omp packages/coding-agent/src/prompts/tools/task.md:33-46; no reference for the approved-design copy (owner, 2026-11-18, 2026-12-05) |
| `guide.md` | Task specs | "Work that builds on an unmerged Task's changes …" | t3code docs/orchestration-v2/orchestrator-mcp-server.md:354-355 and orchestrationInstructions.ts:10,14 (4d5bf2d5); Orca create-github-pull-request.ts:70-110 (issue #690) |
| `guide.md` | Task specs | "For a bug fix, ask for a test …" | pstack skills/poteto-mode/playbooks/bug-fix.md:11; skills/tdd/SKILL.md:9 (issue #952) |
| `guide.md` | Task specs | "Ask for the pull request's Verification section …" | OpenClaw .github/pull_request_template.md:54-62 ("a planned check is not a result") and AGENTS.md:90-94 (b7943beac); t3code CONTRIBUTING.md:89-92 ("'Tests pass' is not evidence"; screenshots for UI changes) (521056e3); omp CONTRIBUTING.md:64-75 (the exact scenario and result) (55d4bdb); pstack skills/poteto-mode/playbooks/bug-fix.md:10-15 (4d5593e); desktop and phone from `web/tests`: [conventions](conventions.md#web-client) (t3code, Omnigent) (owner, 2026-11-27, issue #1280) |
| `guide.md` | Task specs | "Make each spec self-contained: the goal, decisions already …" | omp packages/coding-agent/src/prompts/tools/task.md:38-46 |
| `guide.md` | Waiting | "On a review wake, read the Run again …" | OpenMausBot server/runtime/envelope.ts:184,255 (71ada2b5; the requester checks the report and sends rework itself); Orca src/main/bots/bot-pr-events.ts:1-13 (a5c191cc; nothing wakes a worker's author on its PR); owner, 2026-11-20, issues #967 and #969 |
| `guide.md` | Waiting | "In a session with the owner (Claude Code, Codex), after …" | One controller per Run: Orca src/main/runtime/rpc/orchestration/compatibility/orchestration-legacy-coordinator-authority.ts:39-91 (a5c191cc; only the bound principal writes, another caller is read-only); OpenMausBot server/coordinator.ts:63-64 (71ada2b5; the requester is woken). Applying it to the owner's CLI session is inference the owner accepted (owner, 2026-11-20, issue #969). |
| `guide.md` | Waiting | "A chat with an open Run cannot be …" | Orca orchestration-legacy-coordinator-authority.ts:63-91 (a5c191cc; the stored binding holds); OpenHands SDK openhands-agent-server/openhands/agent_server/conversation_lease.py:167-209 (fb565cfe; a live owner is not displaced); issue #969 |
| `guide.md` | Questions | "A worker asks you when it cannot go …" | Orca mobile/src/session/native-chat/input/prompts/use-mobile-worker-approvals.ts:60 (a5c191cc; a coordinator chat shows its workers' open prompts); OpenMausBot server/coordinator.ts:63-64 (71ada2b5); issue #969 |
| `guide.md` | Questions | "Answer, too, a question about an option …" and "Forward to the owner only a question …" | pstack skills/principle-never-block-on-the-human/SKILL.md:9-15 ("Proceed, then present"; reversible work proceeds; irreversible actions and external messages still need confirmation; "Product direction comes from the human. Execution should not block"); OpenClaw docs/reference/templates/AGENTS.md:15-23 (confirm destructive or irreversible actions; "Ask first: public or outbound actions"); money: this repository's AGENTS.md "Ask first … spending money"; owner, 2026-11-22 (issue #1069) |
| `guide.md` | Results | "For a succeeded architect, send the design to …" | Omnigent examples/polly/config.yaml:185-192; oh-my-opencode packages/senpi-task/src/agents/builtin/plan-reviewer.ts:120-151; no reference for withholding the design before owner approval (owner, 2026-11-18, 2026-12-05) |
| `guide.md` | Results | "A worker that turned auto-merge on finishes …" | pstack skills/poteto-mode/playbooks/shipping.md:8-9 (arm `--auto` on a verified head; a watcher follows the run until it reads merged); scripts/watch-pr/policy.ts:59-140 (merged, closed, a conflict, failed checks); babysit.md:8 (conflicts before CI); the follow-up path of orchestration/followups.go (issue #1053). Without a token the worker waits itself, as before #1053 (OpenClaw landing.md:82, "until verified merge"); the coordinator chose it in review round 2 of PR #1054 |
| `guide.md` | Results | "When the follow-up is refused (the worker's conversation …" | Orca pr-start-point.ts:226-245 (38aa9119); t3code GitManager.ts:1013-1069, 3361-3390 (4d5bf2d5) (issue #690) |
| `review.md` | Review | "`quick` work (for example a README rename) needs …" | Omnigent examples/polly/config.yaml:182-199; no reference for the quick exception (owner, 2026-11-18) |
| `review.md` | Review | "The control plane posts `hypomnema/review` …" | anthropics/claude-code-action agent-approval-check/README.md (a commit status on the head, made a required check; a push moves the head); OpenClaw scripts/pr (a review stamped to the exact head), issues #1279 and #1937 |
| `review.md` | Review | "Review a plan before showing it to the …" | oh-my-opencode packages/senpi-task/src/agents/builtin/plan-reviewer.ts:120-151; no reference for approval and copying specs (owner, 2026-11-18) |
| `review.md` | Review | "A red check gets one fresh build before …" | pstack skills/poteto-mode/playbooks/babysit.md:8 ("Flake earns one fresh build. Only the diff's own failures get a commit"); playbooks/autonomous-run.md:9 (flaky verifiers fixed in their own PR) (issue #952) |
| `review.md` | Review | "Set `profile: reviewer`, `kind` to the work's kind …" | Omnigent examples/polly/config.yaml:182-199; no reference for review_of (owner, 2026-11-18) |
| `review.md` | Review | "Start every review spec with `Review pull request …" | pstack skills/poteto-mode/playbooks/shipping.md:7 (a verdict covers a patch); skills/swarm/SKILL.md:37 (a result without its SHAs is dropped) (issue #953) |
| `review.md` | Review | "Do not restate the reviewer's rules in …" | AGENTS.md "One fact has one home"; the rules live in `deploy/profiles/reviewer.yaml` with their sources (issue #1051). What `review.md` stated until then moved there with its sources: the summary's lines and the Execution list (orchestrate skills/orchestrate/prompts/verifier.md:38-61, references/handoffs.md:130-140; pstack skills/poteto-mode/playbooks/shipping.md:7, a verdict covers a patch; issue #952), and the bar and the proof rule (pstack skills/poteto-mode/worker.md:4, the bar is the whole bar; playbooks/autopilot-full.md:16 and skills/interrogate/SKILL.md:19, block only for what a run or a doc line shows; orchestrate skills/orchestrate/prompts/verifier.md:23, "Run the code"; issue #952) |
| `review.md` | Review | "Copy an owner's acceptance condition into the spec …" | pstack skills/poteto-mode/worker.md:4 ("The bar in your kickoff is the whole bar"); Codex codex-rs/prompts/templates/review/rubric.md:14 (criterion 3, no rigor above the rest) (issue #1051) |
| `review.md` | Review | "Do not rerun a failing test to get a green check." | t3code `AGENTS.md:117`, OpenClaw landing, owner, 2026-11-27 (issue #1281, supersedes #952 for coordinator review) |
| `review.md` | Review | "Only a finding that blocks by the reviewer …" | pstack skills/poteto-mode/playbooks/autopilot-full.md:16 (issues #952, #1051) |
| `review.md` | Review | "An `evidence missing` finding is fixed by …" | OpenClaw .github/pull_request_template.md:54-62 (the Evidence section of the PR body); pstack skills/poteto-mode/playbooks/bug-fix.md:11 (the failing test lands as a commit before the fix) (issue #1280); the finding itself is the reviewer's, in `deploy/profiles/reviewer.yaml` |
| `review.md` | Review | "When the author's answer leaves the pull request's head at …" | pstack skills/poteto-mode/playbooks/shipping.md:7 (a verdict covers a patch, so a body edit leaves the patch the verdict saw); the control plane's one verdict a head (`orchestration/review.go`, `reviewedHead`) and a follow-up on the same review Task replacing its verdict at that head (`orchestration/followups.go`, `FollowUpTask`; `queries/review_verdicts.sql`, `RecordReviewVerdict`) (PR #1418 review round 1, issue #1280) |
| `review.md` | Review | "A verdict of `blocked` is not a pass …" | orchestrate skills/orchestrate/references/handoffs.md:137 ("Re-spawn the verifier once the env is healthy, or escalate. Don't count as verified"); prompts/verifier.md:27 (issue #952) |
| `review.md` | Review | "Size the review to the change. Round 1 …" | pstack skills/poteto-mode/playbooks/autopilot-full.md:5,14 (one full swarm at the code-ready head; a rebase, a conflict resolution or a minor fix gets a single verifier, a wording-only change none); playbooks/shipping.md:7 (a verdict covers a patch, and an older one holds only after its `git patch-id` is compared) (issue #952). pstack supports no review for wording only. A clean merge of the base, a `make migration-fix` rename or wording gets a review of that diff only, pstack's single verifier for a rebase, since the `review` commit status is of one head (claude-code-action agent-approval-check; issue #1279, owner, 2026-11-27); until then issues #952 and #1051 had it need green CI only |
| `review.md` | Review | "After round 3, if any blocking finding …" | Three rounds: Codex codex-rs/ext/guardian-reviewer/src/lib.rs:87 (MAX_REVIEW_ATTEMPTS = 3) and oh-my-opencode packages/memory-core/src/reflection/completion-validation.ts:127 (MAX_REPAIR_ROUNDS = 3, then stop); both run their rounds with no human approval in between. Hermes agent/background_review.py:249 caps the iterations inside one review, not the rounds. The owner chose a report without a question (2026-11-18, issue #871) and moved it to the Inbox with the usual replies (2026-11-28, issue #1331), following the owner-assigned items in `agentapi/inbox.go` and the comment and wake-up path in `inboxstore/handoff.go` (issue #1111). |
| `recovery.md` | A failed Task | "Offer a retry that fits the last cause …" | orchestrate skills/orchestrate/references/handoffs.md:61-67: retry by failure mode, and after two retries abandon rather than make a third attempt (issue #952) |
| `investigate.md` | Investigate and plan | "Use `explorer` for a standalone answer when the …" | omp packages/coding-agent/src/prompts/tools/task.md:28-46; prompts/agents/scout.md:38-65 |
| `investigate.md` | Investigate and plan | "Use `architect` for whole-system architecture design …" | oh-my-opencode docs/guide/overview.md:122, docs/guide/agent-model-matching.md:149; Claude Code's Plan agent; omp packages/coding-agent/src/prompts/tools/task.md:33-46; no reference for approval flow (owner, 2026-11-18, 2026-12-05) |
| `investigate.md` | Investigate and plan | "Never chain `explorer → architect` or `explorer → …" | omp packages/coding-agent/src/prompts/tools/task.md:31-46; Codex codex-rs/core/src/tools/handlers/multi_agents_spec.rs:738-745; no reference for local design and CLI boundary (owner, 2026-11-18, 2026-12-05) |
