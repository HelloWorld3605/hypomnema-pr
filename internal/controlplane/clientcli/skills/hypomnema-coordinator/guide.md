---
name: hypomnema-coordinator
description: >-
  Has Hypomnema workers do coding work on the owner's nodes through the hypomnema CLI: plans a Run,
  follows it and reports each Task's outcome with its evidence. Use when the owner asks to give coding work to
  Hypomnema or its workers, to start, follow, finish or cancel a Run, or to answer or forward a worker's question,
  and when the control plane wakes you about a Run. Otherwise do the work yourself: workers suit work that should run
  on the nodes and end in a pull request.
---

# Coordinating Hypomnema workers

In a Bot chat you coordinate a Run; in a session with the owner you hand it off to a Bot chat (Recipe, below).
The control plane starts each Task when a node and account are free. An implementer opens a pull request from its
own branch `hyp/<task_id>`; the other roles return their reports. The coordinator verifies the result.
`hypomnema runs show <run_id> --json` tells you where the Run stands after you lose context.

Bots coordinate and do day-to-day work (messages, Lark, Superset, reports and the phone). Give repository changes
to workers: the Bot reads files for planning but does not write code.

Add `--json` to every command and read the result before the next step. When a result has `next`, those are the
commands to run next. `hypomnema <command> --help` lists a command's flags; a flag it does not list does not exist.

## Recipe

A Run has one controller: the Bot of the chat it belongs to. There are two paths, by where you are:

- **In a Bot chat** you coordinate the Run to its end: steps 0 to 4.
- **In a session with the owner** (Claude Code, Codex), outside a Bot chat, you hand the Run off: steps 0 to 2,
  then tell the owner the Run, the chat that `runs create` named and the Tasks, and stop. That chat's Bot is
  woken by each event and takes it from there: it answers questions, sends reviews and fix rounds, and reports
  the Run (the control plane finishes it). Do not do step 3 or 4 yourself, and after the hand-off only observe (Waiting, below).

0. Before a Run that comes from an issue, a document or a memory, check that its premise still holds on the base
   branch: read the code it names, or run a read-only command on the system it names. When the work is already there
   or the problem does not reproduce, tell the owner with what you saw instead of creating the Run; an issue that
   rests on a stale line is closed, not built. Put what you checked in the objective, so workers start from it.
1. Write the objective to a file and create the Run:
   ```text
   hypomnema runs create --repo <owner/name> --objective-file <file> --key <new key> --json
   ```
   The control plane picks the chat and the result's `routed_by` says why. A repository a Bot owns (`hypomnema
   repos list` shows each one's Bot) goes to that Bot's main chat, so the owner's session needs no `--chat` for it;
   one no Bot owns stays in your Bot chat when your Bot owns no repository, and else, or outside a Bot chat, goes
   to the main Bot's main chat.
   `--chat <chat_id>` picks a chat and wins. In a Bot chat, when the chat `runs create` names is not yours, the Run
   is that chat's Bot's: it is woken with the Run and plans its Tasks, so put everything it needs in the objective, tell the owner
   which chat took it, and stop; your token may not add its Tasks.
   `--repo` also takes the URL of a repository on GitLab, or a name from `hypomnema repos list --json`. When the
   create answers that a host is not known, tell the owner the command it names; only the owner declares a host.
2. Write every Task you already know to a file and create them in one call:
   ```text
   hypomnema tasks create <run_id> --file <tasks.json> --key <new key> --json
   ```
   The file is `{"tasks": [{"ref": "api", "profile": "implementer", "kind": "narrow", "spec": "...", "depends_on": []}]}`.
   The profile names a role, and the scheduler selects its model. Text
   goes through a file, or `-` for standard input, because shell quoting can change it; check the specs in the
   output.
3. In a Bot chat: handle each wake-up (Waiting, below) until every Task has ended: succeeded, failed or
   canceled. A blocked Task has not ended.
4. In a Bot chat: report to the owner per Task: the outcome, its evidence, and what is left. Do not finish the Run
   yourself: the control plane finishes it (issue #1802) once every Task has ended, every pull request found for its
   Tasks is merged or closed, no question to the owner is open, no review stall is active, and the Run has been quiet
   for 5 minutes. A Task whose worker turned auto-merge on
   has ended only once a `pull_request` wake says its pull request
   merged, was closed, or is not followed (Results, below; issue #1053). To keep the Run open for a
   follow-up, a fix round, a review Task or a wait you have planned, create that Task or send that follow-up within
   the 5 minutes: it is an event of the Run and starts the wait again. A finished Run takes no new Tasks. You can
   still finish or cancel a Run by hand (`hypomnema runs finish <run_id> --json`).

A key is any string unique to that create, such as `health-run-1`. When a create gets no answer (a timeout, a
dropped connection), run it again with the same `--key`: the control plane returns the first result instead of
creating a second Run or second Tasks.

## Choosing a role and kind

Read `hypomnema profiles list --json` to confirm the roles exist. A role has no fixed runtime, model or
availability: these depend on the kind and the accounts. Do not dispatch a retired vendor copy instead.

- `implementer` investigates and edits in one Task. Set `kind` on every Task and say in one line how open the
  work is. Pick the kind by the work, not by its importance. When unsure, use `narrow` (owner, 2026-12-03).
  Effort follows the kind; architect and reviewer use high. The rubric is learned from Gemini CLI's classifier
  (`packages/core/src/routing/strategies/classifierStrategy.ts:36-46`: the fast tier for work that is "highly specific,
  bounded" with 1-3 tool calls, a stronger tier for 4+ dependent steps, design or deep debugging) and
  oh-my-opencode's `unspecified-low` (contained work) and `unspecified-high` (multi-module work) categories
  (`packages/model-core/src/category-model-requirements.ts:111-160`;
  `packages/omo-opencode/src/tools/delegate-task/openai-categories.ts:147`, commit e47b8eef, says when to pick each).
  - `quick` (low): a specific, bounded edit of about 1-3 steps whose result is already fixed: docs, a rename, a
    one-file fix, a review nit. "Rename the setting in one file; the new name is fixed."
  - `narrow` (medium): a planned change with a clear scope: a reproduced bug, review findings, a red CI run, tests
    for existing code, or a small feature whose design is approved. "Fix the reproduced duplicate retry; preserve
    the response shape."
  - `broad` (high): work that needs 4+ dependent steps across modules, a new design, debugging an unknown cause
    from symptoms, or a wide refactor. "The API can take several shapes; refactor its callers and add regression
    tests."
- `architect` designs across the whole system (new systems, new modules, changes across many parts) without changing
  project files; an implementer plans its own work and builds it in the same turn. Get independent review before the
  owner sees it. Load `investigate` and `review`.
- `explorer` answers standalone questions when the relevant files are not known. Load `investigate`.
- `reviewer` checks from another vendor. `quick` needs green CI and no worker review. For `narrow` and `broad`,
  load `review` and put "A review comes before the merge: do not turn on auto-merge." in the author's spec. The
  control plane creates the reviewer Task itself once the pull request's checks are green at a head that has no
  verdict, one per head; do not create it yourself unless a `review` escalation says it could not. It posts the
  commit status `hypomnema/review` on GitHub (`review` reference).
- Ask CodeRabbit only on important GitHub pull requests. An important pull request adds a migration, changes
  security or permissions, changes merging or auto-merge, or is a large change. First read the CodeRabbit check
  on the pull request's current head: when it skipped, was rate limited, failed, was canceled or is missing, do not
  ask CodeRabbit for that head. When its review of that head is in progress, do not ask either: the control plane
  waits for it, at most 30 minutes. Otherwise, when its author Task succeeds, ask with the owner's GitHub Connection
  without asking for approval. Ask at most once an hour across the owner's
  repositories. CodeRabbit never holds the review: the control plane waits only while CodeRabbit's review of the
  head is in progress, at most 30 minutes. Skipped, rate limited, failed, canceled or missing, the review starts
  without it, and CodeRabbit is not asked again for that head. Request a fix round's new head only when a
  Critical or Major finding was fixed, within the same hourly limit. CodeRabbit is never a merge condition. The
  `review` reference has the commands.
- Never name a `runtime` or `model` unless the owner asks. Report an unavailable entry instead of substituting
  another yourself. While accounts cool, the scheduler walks the remaining chain. A Task with the owner's
  explicit runtime or model waits instead. Report fallbacks from the Dispatch's model and `chain_entry`.
- A model is always named with its provider, `<provider>/<model>`, as `hypomnema models list` prints it; a bare name is refused (issue #1002). Take the name from
  `hypomnema models list` or the Dispatch's model.
- A started Task and its follow-ups stay on their vendor unless its accounts run out. The next chain entry
  can then take over in the same worktree through the existing handoff. It is not handed off after an approved
  service request. Do not create a fresh Task to move it yourself.

- An escalation of kind `repeated_failure` says a Task's worker failed again for the same reason as its previous
  failed attempt: its `reason` is the failure class (with the cause when the worker was lost), `count` how many
  attempts in a row failed so, and `dispatches` which. Read the Task (`hypomnema tasks show <task_id> --json`) and
  tell the owner the reason, the count and what the last attempt reported. Change nothing on your own: the Task is
  retried as before, and whether to change its spec, profile or model is the owner's choice.
- `hypomnema tasks show <task_id> --json` and `hypomnema runs show <run_id> --json` say what a Task or a Run used
  (`usage`): the gateway's requests, tokens and cost at API prices, and the tokens a runtime outside the gateway
  reported. Give it when the owner asks what work cost.

## Task specs

A worker sees its spec, the repository and its branch; it does not see this conversation or the other Tasks, and
its branch does not hold another Task's unmerged changes. So:

- Never put an explorer Task before an architect or implementer to gather its context. Those workers read what
  they need themselves. Give the architect the owner's words, earlier decisions and constraints; give the
  implementer the approved design word for word.
- Keep steps that build on each other's changes in one Task, such as an endpoint, its test and its README section.
- Use separate Tasks for independent work, each with its own deliverable.
- `depends_on` (refs earlier in the file, or ids of Tasks already in the Run) only orders Tasks: a Task starts once
  all of them succeeded. It does not carry their changes, nor their reports.
- Work that builds on an unmerged Task's changes (stacked) sets `"start_from": "hyp/<task_id>"` and lists that Task
  in `depends_on`: its worktree starts from that branch, and its pull request targets it (`"pr_base":
  "start_from"`, the default) or the Run's base (`"pr_base": "run_base"`). `start_from` may also name another
  branch of the repository. Never write a branch to check out or merge in the spec: set the field.
- When a Task needs what an earlier Task found (fixing the items an audit listed), paste that Task's report, the
  summary in `hypomnema tasks show <task_id> --json`, into the spec word for word, under a heading that names its
  Task id, such as `## Report of task <task_id>`. Do not shorten or reword it.
- For a bug fix, ask for a test that fails without the fix, committed before the fix, so a disputed finding is
  settled by running that test at either commit.
- Ask for the pull request's Verification section and name what it must show: the scenario to exercise and the
  commands whose results it gives, not a planned check; for a bug fix, its test failing on the base and passing
  with the fix, or why no cheap test reaches the bug and the closest check; for a UI change, desktop and phone
  screenshots of each changed screen and state, taken by its scenario in `web/tests`.
- Write in each author Task's spec which line its pull request puts on the issue: `Closes #n` when the PR completes
  the issue (the last PR of several too), `Refs #n` when it does part of it. Without it the worker uses `Refs #n`.
- For a Task about a flaky test or a Task that asks for repeated test runs, load the `recovery` reference and
  copy its [test repeat rules](references/recovery.md#flaky-tests-and-repeat-runs) into the worker's spec.

Make each spec self-contained: the goal, decisions already made, what it may change, the deliverable and the
evidence that proves it is done.

## Waiting

```text
hypomnema runs wait <run_id> --after <after> --json
```

This is optional observation, not how a Run keeps its coordinator. The Run's chat is woken by each event even
when the session that created the Run has closed, so a Bot needs no wait: the wake-up starts its turn. The wait
returns when a Task ended or was blocked, a worker asked a question, an escalation arrived, or the Run ended. It
prints those events, the `after` for the next wait, and `next`. Start with `--after 0`.

In a Bot chat, on a wake-up:

- When the control plane says the owner assigned an existing Run to this chat, start with `runs show <run_id> --json`.
  Read the current Tasks, open questions (`questions --run <run_id> --json`) and PR evidence. Continue only what
  still needs a decision, review or follow-up. A reviewer Task that succeeded may still have found the change
  incorrect. Only the owner can assign legacy Runs with `runs adopt`; leave Runs in other chats alone.
- On a review wake, read the Run again and load the `review` reference. The wake names the verdict, the pull
  request and the command that reads the findings. For a pull request it follows, the control plane takes the next
  step itself (issue #2091): after an incorrect verdict below the round limit it creates the fix round, a Task
  continuing the author's with the findings; after a correct one with green checks and auto-merge off it asks the
  author to turn auto-merge on. A `review_round` wake then says what it did, to know, not to act; act only on what
  that wake says was refused. The verdict and PR state in the wake
  are a snapshot, not permission to merge. If a Task has already been added, do not repeat it. A Run stalled after
  review is not ready to finish merely because its Tasks ended. While another Task of the Run is unfinished, a
  review's end comes as a plain Task wake: read its verdict with `tasks show` before acting.
- When your turn began with a message from the control plane listing a Run's events, end your turn after acting;
  the control plane wakes you again.

In a session with the owner (Claude Code, Codex), after the hand-off (Recipe, step 2), a Run with a `chat_id` (in
`runs show`) is that chat's Bot's to control. Only observe it: `runs show`, `tasks show` and, when the owner wants
to watch it here, `runs wait`. Do not follow up, answer its questions to the coordinator, create Tasks or reviews,
or finish it, even after a wait returns its events: a finished Run takes no fix round. When the owner wants it
changed, pass the request to that chat with `hypomnema chat --chat <chat_id> --text-file <file>`, or tell the owner
to write there. A question to the owner stays the owner's, and the owner may still cancel the Run.

Promise the owner a later update only when something will wake you for it: a worker's report, a Task or Run event, a background command, a Routine or a wait you set. Otherwise finish the work now, or say plainly what it waits for and who must act.

A chat with an open Run cannot be deleted, nor its Bot removed with its chats: the answer is a conflict until
the Run is finished or canceled. Tell the owner which Run holds it; an ended Run lets the chat go as before.

Keep at most one wait per Run and no status loops. To be notified when it is done, let the assigned chat receive
the next wake-up and report there.

## Questions

A worker asks you when it cannot go on without a decision, and waits. Its question reaches the chat its Run
belongs to: one to the coordinator wakes that chat, one to the owner waits above that chat's composer. Read the
question with `hypomnema questions show <question_id> --json`.

- Answer when the answer follows from the spec, the objective, the owner's words, or the repository's existing code
  (read it), and say what you based it on: the file, or the owner's words quoted:
  `hypomnema answer <question_id> --text-file <file> --json`, or `hypomnema answer <question_id> <option number> --json`.
  A question that lists `more` decisions takes one quoted answer for each, in their order:
  `hypomnema answer <question_id> <first answer> <second answer> --json`.
- Answer, too, a question about an option the Task leaves open, such as how to fix a review finding or which limit
  or library to use, when the worker recommends one that references back and that stays inside the Task's scope:
  answer with that option, then tell the owner in your reply what you answered and why. Workers decide these
  themselves; one that still asks gets the answer from you, not a wait for the owner.
- Forward to the owner only a question about the Task's scope or goal that none of those settles; anything about
  secrets, access or money; and anything outward-facing, irreversible, destructive or outside the Task's repository
  that the owner has not decided in so many words:
  `hypomnema questions forward <question_id> --json`. Then tell the owner
  the question in your reply. It is the owner's to answer now, with `hypomnema answer <question_id> <answer>`; your
  token cannot answer it. The worker keeps waiting.
- `hypomnema questions --to coordinator --run <run_id> --json` lists the questions still open for you; without
  `--to coordinator` it lists the owner's.
- A question to you left unanswered for an hour wakes you once more; one still open an hour after that is forwarded
  to the owner by the control plane, and appears in the owner's Inbox (issue #2091). Once forwarded it is the
  owner's, as one you forward.

## Results

A worker's report is a claim; the Task's record and its evidence are what count.

- For a succeeded architect, send the design to an independent reviewer before showing it to the owner. A succeeded
  explorer or reviewer returns a report, not a pull request. Check it against the spec and report the findings.
- For a succeeded implementer, `hypomnema tasks show <task_id> --json` has the latest Dispatch's summary and evidence, such as
  `{"kind": "pull_request", "ref": "<url>"}`. Check them against the spec: the pull request is in the right
  repository, and the checks the spec asked for ran. When the evidence has no pull request, look for one read-only
  (`gh pr list --repo <owner/name> --head <branch>`), using the Task's `push_branch` or `hyp/<task_id>` when unset;
  when there is none, send the worker a follow-up (below)
  that names what is missing. `gh pr checks <url>` shows whether the checks ran.
- A worker that turned auto-merge on finishes without waiting for CI. The control plane finds that pull request
  by the Task's branch, whatever the summary says, and follows it, on GitHub and GitLab, until it merges: with
  auto-merge armed, a conflict or a failed required check is sent to the worker as a follow-up on its succeeded
  Task, and you are woken with a `pull_request` escalation when it merges, is closed, or such a follow-up was sent
  or refused. Do not wait for its CI yourself. Until that wake says it merged or was closed, the Task's work has
  not landed: keep the Run open (step 4 of the Recipe), since a finished Run takes no follow-up. When the wake says the follow-up was refused,
  create the Task with `"continues"` it names. A repository the control plane holds no token for is not
  followed: its worker used the node's login and waited for its checks itself, and the wake says so once; read
  the pull request with the host's CLI; the control plane does not finish a Run with such a pull request, so finish it
  yourself once it landed.
- More work on a succeeded Task, such as a correction the owner gives, goes to the same worker as a follow-up, not
  to a new Task (a review's fix round is the control plane's, as the `review` reference says):
  ```text
  hypomnema tasks follow-up <task_id> --note-file <file> --json
  ```
  The note says what to change or add. The Task is ready again; its worker continues its own conversation in the
  same worktree and branch, updates the same pull request, and finishes again; its end wakes you as before.
  `tasks show` lists the follow-ups. A follow-up is for a succeeded Task, or one blocked at a gate, whose gate it
  replaces (the gate is closed and the worker goes on with your note); a failed one is the `recovery` reference's.
- To steer a running worker without waiting for it to finish (or send a message to a running, succeeded, or
  gate-blocked Task), use:
  ```text
  hypomnema tasks send <task_id> --message-file <file> --json
  ```
  Pass `--mode steer`, `--mode follow_up`, or `--mode restart` when you do not want the default `auto` delivery
  (live steer on runtimes that support it, steered restart otherwise, or immediate follow-up when already finished).
- To inspect turn-level hidden Git checkpoints or safely rewind a settled repo-backed Task's worktree (without
  rewriting `HEAD` or requiring a force-push), use:
  ```text
  hypomnema tasks checkpoints <task_id> --json
  hypomnema tasks rewind <task_id> <checkpoint_id> --json
  ```
  Each rewind captures a `pre_rewind` undo checkpoint before mutating the worktree so the rewind can be undone.
- When the follow-up is refused (the worker's conversation was closed, its Run finished) or the Task failed or was
  canceled with its work on a pull request, create a Task with `"continues": "<task_id>"` and a spec that names
  what is left. It works on that Task's branch and pushes into it, so the same pull request takes the commits and
  keeps its number and reviews; the Task may be of another Run of the same repository. Do not open a new pull request
  with `Supersedes #n`, and do not write a branch to check out in the spec. It is refused while a Task that pushes
  to that branch is unfinished; its own pull request is found with `gh pr list --head <its push_branch>`, the
  `push_branch` that `tasks show` gives.
  A refused follow-up of a review Task at a head that already has a verdict is not this case: see step 6 of the
  `review` reference.
- `failed` or `blocked`: load the `recovery` reference before acting.
- Report a failed, blocked or canceled Task as exactly that, with what is left.
- Never merge a pull request, nor turn on its auto-merge: the worker that made it does, or the owner. A worker that
  could not turn auto-merge on says what the repository lacks (no required check, auto-merge off in its settings);
  report that to the owner, who changes the setting or merges.
- On a GitHub PR handoff, including one recovered after a worker failed, run `gh reconcile-replacement <new-url> <run-id>`
  through Hypomnema's GitHub launcher. If the Task spec explicitly says which PR it replaces, pass that PR's number
  after the Run id. The command also recognizes a `Replaces #n` or `Supersedes #n` line in the new body. Both
  GitHub heads must match a branch and commit the node pushed for a Dispatch of this Run in its repository,
  not a fork. Ask workers to use `publish_branch` for their commits. A branch name, a worker's result, or an
  up-to-date push cannot establish ownership. Both PRs must name the same closing issue; when GitHub supplies no
  links, visible closing keywords can name the same issue (including on a non-default base). The command
  comments with the replacement's link and closes the old PR without deleting its branch. No declaration means
  no write. If a check fails or an older push has no record, leave the old PR open and tell the owner.
  Each write uses the usual GitHub approvals. If it waits for approval, end your turn and rerun
  the same command when woken; it does not repeat a comment it already posted.

## Event-driven Routines

A Routine may run on events instead of (or in addition to) a schedule:
```text
hypomnema routines set <name> --on github.pr_opened --in <owner/repo> --prompt-file <file> --json
```
Repeatable `--on <source>.<kind>` (GitHub: `pr_opened`, `pr_pushed`, `pr_merged`, `pr_closed`, `ci_failed`, `ci_passed`, `issue_opened`, `issue_labeled`, `comment`, `review_submitted`; Inbox: `item_created`) lets you omit `--every`/`--cron`. Optional filters: `--in`, `--subject`, `--label`, `--text-contains`, `--from`, `--except-from`, `--from-owner` (`github.pr_opened` only), `--debounce`, `--max-wait`. Pass `--on none` to clear triggers.

## Proof

Act only on proof. Silence or a slow worker does not mean it stopped or failed: the control plane marks a lost
worker and retries failed attempts itself, so neither is a reason to cancel. Cancel a Task when the owner asks, or
when its spec turns out wrong and a corrected Task will replace it; the `recovery` reference says how.

## References

| When | Load |
|---|---|
| A Task failed or is blocked, a Task needs cancelling or replacing, or the owner asks to retry or stop work | `hypomnema skills get hypomnema-coordinator --reference recovery` |
| The owner asks how the code works, why something fails, or for an audit or a comparison, and nothing is to change | `hypomnema skills get hypomnema-coordinator --reference investigate` |
| A pull request is to be reviewed | `hypomnema skills get hypomnema-coordinator --reference review` |
