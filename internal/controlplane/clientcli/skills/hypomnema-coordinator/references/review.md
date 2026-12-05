# Review

`quick` work (for example a README rename) needs green CI and no worker review. `narrow` and `broad` work (for
example a queue fix or a refactor) needs a reviewer from another vendor. The author's spec says "A review comes
before the merge: do not turn on auto-merge." Hold the PR if no independent reviewer can run.

The control plane posts `hypomnema/review` on the current GitHub head. A worker head awaiting
review is pending. A correct verdict passes it, an incorrect verdict fails it, and a blocked review
leaves it pending. A verified quick head passes without review. Read CI separately from this
status when deciding whether the author's CI passed.

Review a design before showing it to the owner: use `profile: reviewer`, `kind: broad` and `review_of` set to the
succeeded architect Task's id. For example, "Check whether this retry design is executable; verify the cited paths
and the acceptance checks", followed by the design verbatim. Ask the architect to address blockers. Once the owner
approves, put the design on the issue and pass it verbatim to the implementer.

If GitHub reports a rate limit, run `gh api rate_limit` on the affected host.
This call does not count against the primary limit.
Wait until the exhausted quota resets (`X-RateLimit-Reset`) before resuming.
For a secondary limit, honor `Retry-After` if present. If neither delay is given for a secondary limit,
wait at least one minute before resuming. Report the limit and the wait in your review report.

1. Start from a Task that succeeded with a pull request in its evidence (`hypomnema tasks show <task_id> --json`).
   Look at its checks first (`gh pr checks <url>`).
   Do not rerun a failing test to get a green check. Hold the merge until the failure is fixed or, for a flaky
   test, the test is quarantined with an issue and a note visible to the owner (issue #1281).
   When a review or fix Task investigates a flaky test or asks for repeated test runs, load the `recovery`
   reference and copy its [test repeat rules](recovery.md#flaky-tests-and-repeat-runs) into the Task's spec.
   Ask CodeRabbit only for an important GitHub pull request after its author Task succeeds. An important pull
   request adds a migration, changes security or permissions, changes merging or auto-merge, or is a large
   change. For other pull requests, follow the usual review path. Before any request, read the `CodeRabbit`
   check on the pull request's current head (`gh pr view <url> --json headRefOid`):
   ```sh
   gh api --method GET repos/<repo>/commits/<sha>/check-runs -f check_name=CodeRabbit
   ```
   When the check skipped, was rate limited, failed, was canceled or is missing, do not send the request for
   that head: CodeRabbit is skipped for it. When it is in progress, do not send it either. If you already
   requested this head, do not ask again. Before each new request, check the time of the last request across the owner's
   repositories, including other Runs. Use the owner's trigger comments and their GitHub `created_at` timestamps
   as the record. Skip the request if you already asked within the past hour. Otherwise send:
   ```sh
   gh api --method POST repos/<repo>/issues/<number>/comments -f body='@coderabbitai review'
   ```
   Use the Hypomnema GitHub launcher with the owner's Connection. This comment needs no approval. Keep the
   comment and head in the Run's review report so a wake or handoff does not ask again.

   CodeRabbit never holds the review. The control plane creates the reviewer Task once the pull request's checks
   are green at its head; it waits only while CodeRabbit's review of that head is in progress, and at most 30
   minutes after the rest of the CI ended. Skipped, rate limited, failed, canceled or missing, the review starts
   without CodeRabbit: do not ask CodeRabbit again for that head, and do not wait for it.
2. For a `narrow` or `broad` Task's pull request, the control plane creates the reviewer Task itself, in the
   same Run, once the pull request's checks are green at a head that no verdict covers: one per head, with
   `review_of` set to the author Task, and the spec below. A newer head cancels the review of an older one that
   has not ended; a review canceled by you or the owner is never started again by the control plane for that head.
   Do not create it yourself: a second review of a head that a review Task of the Run is still
   reviewing is refused, naming that Task. Create it yourself only when a `review` escalation says the control
   plane could not, for a plan, for a `blocked` review (step 6), or when the owner asks for a head whose review
   was canceled. Then set `profile: reviewer`, `kind` to the
   work's kind and `review_of` to the succeeded author Task's id, in the same Run so the scheduler excludes the
   vendor that actually did the work. Never specify a model yourself.
3. Create the review as a Task in the same Run:
   ```text
   hypomnema tasks create <run_id> --file <tasks.json> --key <new key> --json
   ```
   Start every review spec with `Review pull request: <canonical PR URL>` on its own line, then `Head: <sha>`, the
   pull request's head now (`gh pr view <url> --json headRefOid`), on the next. A head gets one verdict: the
   control plane refuses a review of a head that already has a `correct` or `incorrect` verdict, from any Run, and
   names that Task and verdict; read that Task instead of asking again. A `blocked` verdict does not count. A
   review of a pull request that has a verdict gets a `## Reviewed head` section with the head that verdict covers,
   for step 7's `git diff <reviewed_sha>..<head>`. In the first round,
   give the reviewer the spec the change was made from, but not the author's report or transcript, so the
   reviewer judges the change itself.

   Do not restate the reviewer's rules in the spec: the `reviewer` profile holds how it reviews, which findings
   block, what it runs, how it answers CodeRabbit and the lines its summary starts with
   (`hypomnema profiles show reviewer --json`). The control plane records a verdict only when the summary has both
   its `Verdict:` and `Head:` lines.

   Copy an owner's acceptance condition into the spec word for word, as one line. Never restate it as a general
   property for the reviewer to hunt: "only delete what is safe to delete" stays that line, not "check every
   deletion this change could make".
4. Wait as for any Run. When woken, read `hypomnema runs show <run_id> --json` and the review Task's summary and
   findings (`hypomnema tasks show <task_id> --json`). If the Run is closed or the next Task is already queued,
   do not dispatch it again. When the review left `review_stall`, act on the branch below before ending your
   turn. If the verdict is unknown, get the actual verdict from the summary's `Verdict:` line (`review_stall`
   shows `blocked` as `unknown`); never treat it as correct.
5. A verdict of correct: read the PR's current merge state, head and required checks, since the wake is a snapshot.
   If the PR already merged, report it and finish the Run. If it conflicts or must be brought up to date, send
   the author a follow-up to merge the base, resolve any conflict, rerun checks, and report the new head. A head
   past the verdict's `Head:` gets what step 7 says for its change.
   For red checks, follow step 1 and have the author report the updated head once the failure is resolved.
   For pending checks, have the author use `gh pr checks <url> --required --watch --interval 60`, or
   `hypomnema ci wait <url>` on a repository the owner's GitHub App is installed on, which takes the same
   `--interval` and waits for every check and workflow run of the head.
   For an unmet policy or permission the author cannot fix, tell the owner what is blocking the PR and
   leave the Run open. If auto-merge is already armed, leave it armed and wait for the merge wake.
   With a correct verdict and green CI on a mergeable PR with auto-merge off, the control plane tells the author
   that review passed and asks it to turn on auto-merge if the spec permits it, as a follow-up on its Task, once
   per head, and wakes you with a `review_round` escalation that names the follow-up (issue #2091). Do not send it
   again. Only when that wake says the follow-up was refused, create the Task with `"continues"` it names, whose
   spec asks for the same; for a pull request the control plane does not follow (a wake said "not followed"),
   send the follow-up yourself:
   ```text
   hypomnema tasks follow-up <task_id> --note-file <file> --json
   ```
   Report the pull request as reviewed, then report what the author says: merged, auto-merge on, or what the
   repository lacks for it, which the owner settles. You never merge nor turn on auto-merge yourself.
   Auto-merge on is not merged: the control plane follows it and wakes you, as the guide's Results say (issue #1053).
   CodeRabbit is never a condition of its own: its findings count through the verdict, which the reviewer
   profile says how to reach.
6. Findings that make the change incorrect: if `review_stall.waiting_for_owner` is true, use the stop rule below.
   Only a finding that blocks by the reviewer profile's rule makes it incorrect; an `incorrect` verdict where
   none does is handled as `blocked` (below), never as a pass.
   Otherwise the control plane sends the fix round itself, at once, without asking the owner (owner, 2026-11-18,
   issue #871; issue #2091): on its next read of the pull request it creates one Task with
   `"continues": "<task_id>"`, the author's profile, kind and routing, whose spec is the findings word for word, the
   head they are of and the standing rules (fix every P1, test first, merge the base on a conflict, regenerate
   generated files, do not merge). It pushes into the same branch and pull request (issue #690), and its new head
   gets its review once green (step 7). You are woken with a `review_round` escalation naming the fix Task, to know,
   not to act: do not send the findings again. It does nothing while a Task of an open Run already works on the
   pull request, so a fix you sent first is never doubled. Send the proven findings yourself only when that wake
   says the fix round could not be created, or for a pull request the control plane does not follow (a wake said
   "not followed"): as a follow-up on the author's Task, the findings pasted word for word,
   ```text
   hypomnema tasks follow-up <task_id> --note-file <file> --json
   ```
   and, when the follow-up is refused, as a fix Task with `"continues": "<task_id>"` whose spec lists them. On
   GitHub the worker uses `publish_branch` so the node records the updated head for the Run.
   An `evidence missing` finding is fixed by running what is missing and putting what it showed into the pull
   request's Verification section (`gh pr edit <url> --body-file <file>`), with a commit when it needs a test.
   When the author's answer leaves the pull request's head at the verdict's `Head:` (only the body changed), a new
   review Task of that head is refused. Send the review Task itself a follow-up instead, with the author's answer
   word for word, asking it to review the same head again:
   ```text
   hypomnema tasks follow-up <review_task_id> --note-file <file> --json
   ```
   Its new verdict at that head replaces the old one. The reviewer only reviews again: it never pushes.
   When that follow-up is refused (the review's conversation was closed), do not create a new review Task nor a
   `continues` Task for that head: the head already has a verdict, so a new review of it is refused too. Tell the
   owner in one line that the head's review cannot be run again and why, and leave the Run and pull request open
   with auto-merge off (Polly stops and escalates to the user with specifics when it cannot go on, omnigent
   `examples/polly/skills/cross-review/SKILL.md:60-61`). Step 7's new review Task is for a head that moved.

   A verdict of `blocked` is not a pass and not a fix round. When its cause is gone, create one new review Task
   with the same spec and `## Blocked review (Task <review_task_id>)`, that review's summary word for word. When
   the cause needs the owner (an account, a login), or the new review is blocked too, tell the owner in one line
   what stops it and leave the Run and pull request open with auto-merge off.
7. Request CodeRabbit on a fix round's new head only when a Critical or Major finding was fixed on an important
   pull request. Read its check and keep the hourly limit as in step 1. The `review` command requests an incremental
   review. The updated pull request, at its new head, is reviewed by a new review Task, which the control plane
   creates once that head is green (step 2). Unlike the first round, its spec carries
   what the rounds before found, so it can tell what was fixed: the pull request's URL, `Head:` set to the updated head, and
   the spec as before, then
   - `## Earlier review (Task <review_task_id>)`: that review's verdict, its `Head:` and its findings, pasted word
     for word;
   - `## The author's answer (Task <task_id>)`: the report the worker gave after the follow-up, word for word;
   - `## Still disputed`: each finding the author did not fix and said why, or none. The control plane writes the
     first two and leaves this one out: the author's answer says what it did not fix.

   Size the review to the change. Round 1 was the full review at the code-ready head. From round 2, ask the
   reviewer to check each earlier finding (fixed, still open or disputed) and only `git diff <reviewed_sha>..<head>`,
   where `<reviewed_sha>` is the earlier `Head:`, and set `"effort": "medium"` on the Task. Review the whole change
   again, at the usual effort, only for new behavior, a redesign or a large new diff. A head whose only change
   since the reviewed head is a clean merge of the base, a `make migration-fix` rename of the change's migrations
   or wording needs only a review of that diff, at `"effort": "medium"`, for its review status. Every verdict
   names the head it covers.
   After round 3, if any blocking finding remains, the control plane reports the verdict and remaining blockers in
   the owner's Inbox (issues #871 and #1331). Use `inbox_comment` on the item named in the wake-up to post your own
   recommendation and why. The owner can reply in the item's comments or in this chat with “one more round”,
   “merge as is and open an issue for the rest”, or “stop”. End your turn without waiting for a reply. Leave the
   Run and pull request open with auto-merge off and add no Task.

Other findings go into your report as follow-ups; they do not hold the pull request back.
