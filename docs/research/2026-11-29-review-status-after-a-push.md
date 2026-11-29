# The `review` status after a push

2026-11-29. Question: the `review` commit status (issue #1279, PR #1286) is on the exact head a reviewer judged
correct. A worker or coordinator often pushes once more before the merge (a merge of main, `make migration-fix`). The
new head has no status, so a required `review` would block it. How does a later commit get the status, or a new
review, without letting unreviewed code through? The owner approved only this research (2026-11-29); no design is
approved. Code read on `origin/main` e4ab28ba. Measured with read-only `gh` and a scratch clone of the PR heads
(`refs/pull/N/head`, outside the repository). Reference clones are in `.tmp/`; their commits are in the table.

## What we do today

- A status is posted only for a recorded verdict on a full head SHA, or "no review needed" on a head the quick Task
  itself pushed (`orchestration/reviewstatus.go:16-40`, `quickHead` `:197-210`). It is posted only if the PR's head
  still equals the queued head; otherwise the row ends `moved` (`:358-360`). A narrow or broad Task gets a status only
  from a reviewer verdict. A head that moved has none until reviewed (`docs/ci.md` "The `review` status").
- A PR no Task made (Dependabot, the owner's branch) gets nothing; the owner posts by hand with `gh api .../statuses/<sha>`
  (`docs/ci.md`). `main` requires `Required` and `migrations-current`, `enforce_admins: false`, `strict: false`
  (`gh api repos/kl3inIT/hypomnema/branches/main/protection`, read 2026-11-29). `review` is not required yet.
- After a fix round the coordinator sends a new review Task: "a clean merge of the base, a `make migration-fix` rename
  ... needs only a review of that diff, at `"effort": "medium"`" (`hypomnema-coordinator/references/review.md:126-132`;
  step 5 `:81-84`). The worker merges main and runs `make migration-fix` right before auto-merge
  (`AGENTS.md` "A migration is made with"; `internal/node/runner/prompt.go:253-256`). GitLab has no push record, so a
  quick head there gets no status (`PR #1286` round 4; `docs/ci.md`).
- The same shape exists for `migrations-current`: a workflow from `main` on `pull_request_target` posts a status
  (`.github/workflows/migrations-current.yml:3-9`), the owner made it required after it had run on open PRs (#1263).
  #1263 records "Require-up-to-date was refused (it re-runs CI on every move of main)"; merge queue is org-only.

## Measurement

33 merged PRs, #1320 to #1400, merged after the first `review` status (2026-11-28 06:20Z, the backfill after v0.9.146).
No Dependabot among them. `review` per commit read through GraphQL `commit.status.contexts`; the reviewed head is the last
commit with `success`. For a later head I used the PR's own diff against its merge base with main at merge time,
`git patch-id --stable` before and after, and `git show --remerge-diff` for each merge (0 lines = clean).

| Class | PRs | Count |
|---|---|---|
| Final head is the reviewed head (quick or reviewed) | 1400 1384 1381 1327 1321 | 5 |
| Clean merge of main only, own diff identical | 1396 1341 | 2 |
| Clean merge of main plus a `migration-fix` rename (R100), own diff identical apart from the file name | 1388 1342 1337 1329 1326 1323 | 6 |
| Rename only | 1359 | 1 |
| Merge with conflicts resolved by hand (remerge diff 39 to 704 lines; several touch `*.gen.ts` and `*.sql.go`) | 1385 1344 1343 1333 1325 | 5 |
| ... of which also a real code commit after review (`sources.json`) | 1385 | 1 |
| Only failure statuses (an `incorrect` head, no later success) | 1387 1364 1363 1324 1322 1320 | 6 |
| No `review` status at all | 1394 1391 1386 1376 1371 1367 1357 1332 | 8 |

So 14 heads moved after a success: 9 were mechanical (own diff identical, checked with and without `--verbatim`), 5 had
changes nobody reviewed under that status (conflict resolutions; one also a new commit). I cannot see from GitHub whether a
Task reviewed those later heads: verdicts are in the control plane's `review_verdicts`, which I did not read. 

**Checked afterwards against the control plane** (the reviewer Tasks' results, read with the owner's token): of 22
`correct` verdicts, each naming a full head, 13 have a `success` on that head and 9 have none (#1357, #1363, #1364,
#1367, #1371, #1386, #1387, #1391, #1394). All 9 were merged at the reviewed head 7 to 16 seconds after the verdict.
`postReviewStatus` posts nothing on a pull request that is no longer open (`statusClosed`), so the likely reason is
that the merge came before the follower's pass; the queue's rows were not read. These 9 are among the 14 with no
success above: they were reviewed. The other 5 (#1320, #1322, #1324, #1332, #1376) were not checked. A merge that waits
for a required `review` would leave the pull request open for that pass (inference, not run); a posted status came 4 to
48 seconds after its verdict. So the 28 of 33 that a required check "would have blocked" is too high: 9 of them only
had to wait, and up to 19 (the 14 moved heads and these 5) needed something more. Patch-id alone would pass 2 of the 14
moved heads; 7 more differ only by the migration's new name, and 5 need a review.
For the 5 moved heads with hand-resolved conflicts, the chat history that was read (not all of it) shows a `correct`
verdict only for the earlier head. That suggests the later head was not reviewed, but does not prove it.

Not measured: Dependabot (25 PRs ever, 8 merged; 2 merged since 2026-11-10) and the owner's own branches (60 of 300 merged
since 2026-11-10 are not `hyp/` branches). Their commits carry committers other than `hypo-bot[bot]`; the
Task commits and merges looked at first carry `hypo-bot[bot]` (`git log --format=%ce` on #1396, #1388, #1400), but not
all do: of the 35 latest merged `hyp/` pull requests, 3 (#1317, #1318, #1327) have no commit with that committer, and
120 of their 326 commits name `kl3inIT`.

## What the references do

| Reference (commit or URL) | What voids a review | What carries it over; how "unchanged" is decided | Merge of base, conflicts, renames, generated | Who carries |
|---|---|---|---|---|
| GitHub branch protection, docs "About protected branches" | Pushes "that affect the diff"; Update branch; a changed merge base | Diff unchanged keeps it; the algorithm is closed, not verifiable | Merge base that "introduces new changes" dismisses; renames and generated files not described | GitHub; anyone with write access can dismiss by hand |
| GitLab `ee/app/services/merge_requests/reset_approvals_service.rb:21-28`, `ee/.../base_service.rb:271-313` (master 8dac36df) | New push, if "Remove all approvals" is on | Approval deleted only when its stored `patch_id_sha` differs from the MR's current one | Docs: patch-id gives "better reset decisions" on `git rebase` and `git merge <target>`; renames and generated not described | The server, no human |
| Gerrit `Documentation/config-labels.txt:346-420`, `ChangeKindCacheImpl.java:233-283` (3e0f837) | Every new patch set, unless `copyCondition` matches | `NO_CODE_CHANGE`, `TRIVIAL_REBASE`, `MERGE_FIRST_PARENT_UPDATE`: replay the prior patch set on the new parent in memory, same tree = trivial | A rebase needing conflict resolution is `REWORK`; any IO or large-object error is `REWORK` (fail closed); a merge commit qualifies only if just its first parent changed | The server, by project config |
| Gitea `services/pull/pull.go:476-505,551-573` (6057629) | A push, if the diff to the merge base changed | `git diff --name-only <new> <old> <merge-base>` non-empty = changed (inferred from git's three-argument diff; not run) | The merge base is recomputed first, so a base merge that leaves the files alone keeps approvals | The server |
| Prow `lgtm` `pkg/plugins/lgtm/lgtm.go:419-485` (6dceccd) | Any `synchronize` removes `lgtm` | Opt-in `store_tree_hash`: keeps it if the head's tree hash equals the one stored at `lgtm`; a merge of main changes the tree, so it voids | Author in `trusted_team_for_sticky_lgtm` keeps `lgtm` on every push | The plugin; the trusted author's team |
| pstack `skills/poteto-mode/playbooks/shipping.md:7` (cursor/plugins e58dd04) | A moved head | Compare `git patch-id` at the verdict SHA and now; equal = the verdict stands | Differing patch: "The change itself still gets fresh checks and a review, because the old verdict never saw it" | The coordinator agent |
| claude-code-action `agent-approval-check/README.md:11-27,88-120`, `agent_approval_check.py:12-58` (acfe799) | A push moves the head; `/approve <old-sha>` goes stale | Nothing carries; a human `/approve <head-sha>` or a native approval is needed; native staleness is GitHub's | A PR with no agent commit gets `success: No agent activity`; any error exits non-zero (fail closed); a status on a SHA satisfies every PR with that head (sibling guard) | A human with write access; workflow from the base branch |
| bors-ng `lib/worker/batcher.ex:427,1003-1007` (ca72579) | Head differs from the head at `r+` | Nothing carries; opt-in `up_to_date_approvals` counts only reviews on the exact head | Head moved while testing is `:race`, retried | The bot |
| OpenClaw `docs/reference/scripts/merge-admission.md:10`, `scripts/pr` (e0cdb71ce) | A head, tree or review that differs from the pinned one | Exact head and tree OID; main moving ahead is accepted, the PR head is not rewritten | "Never rebases automatically" (`scripts/pr:1751`) | The `scripts/pr` workflow |
| Mergify `dismiss_reviews`, docs.mergify.com/workflow/actions/dismiss_reviews | Any new push (`synchronize`) | Nothing carries; a push Mergify itself made (update, rebase) is not a trigger | Base merges by others not described | Mergify's own pushes |

Not found: Coder and Omnara (no review-void logic in the clones), Graphite and Kodiak (not read).

**Common default.** All 10 void a review when the head moves (10 of 10). Six carry it only when the reviewed content is
the same, decided by a machine from the diff or tree: GitHub, GitLab, Gerrit, Gitea, pstack, and Prow (opt-in). Four
treat any move as new (claude-code-action, bors-ng by default, OpenClaw, Mergify except its own pushes). None carries a
hand-resolved conflict or a new commit (GitLab and pstack by patch-id, Gerrit as `REWORK`, Prow by tree). Where it can
fail, 3 of 3 that say so fail closed (Gerrit, claude-code-action, GitLab's missing patch-id counts as changed,
`ee/.../refresh_service.rb:135-140`). The carrier is a server or a bot, not the author, except Prow's trusted team.

## Recommendation

One workflow, `review-carry`, from `main` on `pull_request_target` (opened, synchronize, reopened) and on push to main
for open PRs. It never runs PR code. The control plane keeps posting verdict statuses unchanged.

| Case | Rule | From |
|---|---|---|
| Who computes and posts | A workflow in the repository, with `statuses: write`, reading the PR through the API and fetching only the PR head for git plumbing | `agent_approval_check.py:12-22` (base-branch workflow, fail closed); `migrations-current.yml:3-9` (our precedent); the control plane keeps no clone (inference) |
| Which commit is the reviewed one | The latest commit of the PR with a `review` verdict from the control plane, and only when it is success: a later `failure` is never passed over for an older success. How the workflow tells the control plane's status from one that others post is open (question 4) | GitLab `reset_approvals_service.rb:21-28` |
| Clean merge of main | Post success on the new head if `git patch-id --verbatim` of the PR's own diff (merge base with main to head) equals that at the reviewed head. Description "carried from <sha>: same patch-id" | GitLab; pstack `shipping.md:7`; Gerrit `TRIVIAL_REBASE`. Measured: 2 of 2, and 9 of 9 apart from the rename |
| Merge with conflicts, a real code change | Patch-id differs: no status, a fresh review of the diff since the reviewed head (today's step 7) | pstack `shipping.md:7`; Gerrit `REWORK`; Prow tree hash |
| `make migration-fix` | No reference treats a pure rename as unchanged: it falls under "differs", a review as today. Open question 1 | Gerrit, GitLab, pstack have no rename rule |
| Generated files | Same: part of the PR diff, so a change there is a change. Open question 2 | no reference exempts them (pstack exempts tests, docs and lint config for build lanes only) |
| Quick Task | Unchanged: its own pushed heads get "no review needed" from the control plane | `reviewstatus.go:197-210` |
| Human and Dependabot PRs | Nothing automatic: the owner posts the status by hand, as `docs/ci.md` says today. **Rejected**: an automatic pass when no commit has committer `hypo-bot[bot]`. It would have passed 3 of 35 worker pull requests, and whoever writes a commit chooses its committer | `docs/ci.md`; claude-code-action passes a PR with no agent commit (README `:11-14`), departed from because of this measurement |
| GitLab | No change: no workflow there; post by hand as `docs/ci.md` says. Open question 3 | no reference for a GitLab workflow of ours |
| The comparison fails (fetch, IO, no reviewed ancestor, missing patch-id) | No status, so the required check blocks | Gerrit `:117-122`; claude-code-action README `:113`; GitLab `:138` |
| Order | (1) merge the workflow and run it on the 9 open PRs (6 are `hyp/` branches), tell the owner the count first; (2) look at what it posted; (3) the owner adds `review` to required checks | #1279 table last row; #1263 |

Complexity: one workflow and one script, no state, no new table, and no second place where "reviewed" is decided. Failure
modes: a missing run leaves a PR blocked (visible and fixable by hand), never merged. Rejected: the control plane
computing it, because it holds no clone and would need a compare-API reimplementation of patch-id (inference).
Not chosen because the owner refused it or no reference does it: require-up-to-date, and a new review for every head.

## How unreviewed code could still get through

- Whitespace: `git patch-id --stable` strips whitespace (tested locally, git 2.53: `"a b"` and `"ab"` give one id), so
  a whitespace-only change would carry; `--verbatim` closes it. No reference says which they use (inference).
- A clean merge whose main changes interact with the PR carries the review; only CI sees it. This is true today too,
  with `strict: false`.
- Anyone with push access can post a `review` status (GitHub REST docs: "Users with push access ... can create commit
  statuses"), and `main` has `enforce_admins: false`. Nothing in this design stops either.
- The same SHA on two PRs (stacked branches) shares one status (claude-code-action's sibling-PR guard; not copied here).

## Open questions for the owner

1. A pure migration rename is 7 of the 14 moved heads (21% of 33). Treat an R100 rename under `migrations/` as unchanged
   (no reference; it would be "owner, date")? Otherwise each costs a review, as today.
2. Generated files: same question, 1 of 14 (1333's second merge).
3. GitLab: keep manual, or give it a CI job later?
4. How does the workflow know a status came from the control plane? Anyone who can push can post one with the same name.

## Not verified

GitHub's real staleness algorithm and whether a merge of main dismisses (docs only); GitLab's `with_invalid_patch_id_sha`
scope (not fetched); Gitea's three-argument diff (inferred); Graphite and Kodiak; Prow Tide; whether `review` can be pinned to one app as a required source.
