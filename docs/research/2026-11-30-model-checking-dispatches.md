# Model checking the Dispatch lifecycle

2026-11-30. Question: should verification include a state-machine check, as pstack's `/create-formal-verification-skill`
and `/statechart` do? The owner approved **one trial on Hypomnema's own Dispatch code, after #1444** (2026-11-30). It is
not a platform feature, and no pull request is required to run it. Earlier pstack studies (#952 to #955, #1051, #1069,
#1280) do not cover these skills: their bodies and comments were searched. #1280 (PR #1418) stays as it is.

## What we have

- The allowed status changes are tables, and a test checks every (from, to) pair, after Coder (#19 section 4;
  `internal/controlplane/orchestration/transitions.go`, `TestEveryDispatchTransitionPair`). Some tests cover restarts. A
  search for rapid, `testing/quick`, porcupine and Go fuzz tests found none, so no test found generates orders of events.
- #1444: a node adopted a worker whose Dispatch was still `starting`. Its question and its finish were refused, and a
  verdict was lost. `reportable[DispatchStarting]` (`dispatch.go:557-564`) has three failure classes and no success. The
  root cause is not known, so this does not show that a model would have found it.

## References read

| Reference | What it does | Fit |
|---|---|---|
| pstack `skills/create-formal-verification-skill/SKILL.md` (cursor/plugins e58dd04, MIT) | One property; a model checker for bad orders (TLA+ by default); each part points to code; the check is seen failing on broken code; findings do not weaken the property; bounds are stated | The trial's method |
| pstack `skills/statechart/SKILL.md` (e58dd04) | Runs TLC, draws a Mermaid chart, gives the shortest path to a broken rule; a bug path is replayed against the code | For the owner to read |
| pstack `skills/maintain-formal-verification-skill/SKILL.md` (e58dd04) | Reads covered code changed since a sync commit, updates the model from the code, breaks it again | Only if the check is kept |
| etcd-io/raft `tla/README.md` | Model checking, then validation of real traces against the model | One way to compare with code |
| Nomad and Temporal `go.mod` | Both list `pgregory.net/rapid` v1.3.0, whose README names state machine tests | Later option; how they use it was not read |

## What users and measurements say

- **pstack's author**: an evaluation of the maintain skill (54 runs, cursor/plugins PR #716) reports "no real gain" in
  correctness. With the skill, 11 of 11 reports whose final check passed showed a deliberate break and its catch; the
  other arms did so in 5 of 10 and 4 of 10. In a post read on a repost page (potibo.dev, 2026-11-05), the author warns
  of drift, pairs the check with running the code, and keeps it for the parts that need it.
- **Reports in cursor/plugins**: #1235 (open): a rule "holds" because the action that could break it never fires, and the
  report drops TLC's warning; PRs #1254 and #1303 were open. PR #1221 (open; one project, one run per wording): one guard
  was broken to prove the check, and with the other removed all 13 server tests passed. #1271 (closed by its reporter as
  not planned) is about `create-verification-skill`, not TLA+: 7 of 12 deliberate breaks passed; after each journey had
  to be shown failing, 16 of 16 were caught.
- **Users**: aran.dev (three problems: rules broke, not every counterexample is a live bug, upkeep over months untried),
  alexop.dev (three bugs in a 19-line example; the model does not check the code), dantelearn.com (search extract only:
  a retry bug that 240 passing tests missed).
- **Limits**: SIGOPS on SysMoBench (2026): leading models are near perfect on syntax but average about 46% on
  conformance and 41% on invariants; its authors report full scores for their own agent, Specula. Hillel Wayne
  (2026-03-10): AI writes obvious properties. Datadog (page cut at 20,000 characters): checking production against its
  specifications found conflicting placements that had persisted for about a year.
- **Gaps**: Reddit's direct read was refused, and its fallback kept three items, none from the pstack query. YouTube
  videos and comments were not read, X was not searched directly, and the model ranking fell back to code. Most user
  posts found are first tries, so this is not a view of the whole community. No report found covers months of use.

## The trial

| Decision | From |
|---|---|
| One property: a result a worker has finished with is recorded, or its Task is tried again with a clear reason | #1444 "Rule"; one property, pstack |
| TLA+ with TLC, read with `/statechart` | pstack's default for bad orders of events |
| The owner approves the property in plain words; it is never weakened to pass | pstack; aran.dev |
| Each guard the property rests on is broken alone, and the check must catch each | cursor/plugins PR #1221 |
| Read TLC's own output, its warnings and the actions that never fired, not only the report | cursor/plugins #1235 |
| A counterexample is replayed on the real Go code; a pass still needs a test of that code or real traces against the model | pstack `/statechart`; alexop.dev; etcd-io/raft; SIGOPS |

The trial does not change product code; a bug it finds gets its own issue. It reports real bugs, false alarms, time,
tokens and expected upkeep, and the owner then decides whether to keep it. Finding no bug does not show that there is
none. Offering this to other projects' workers would be a separate design.

Links: [PR #716](https://github.com/cursor/plugins/pull/716), [PR #1221](https://github.com/cursor/plugins/pull/1221),
[#1235](https://github.com/cursor/plugins/issues/1235), [#1271](https://github.com/cursor/plugins/issues/1271),
[SIGOPS](https://www.sigops.org/2026/can-llms-model-real-world-systems-in-tla/),
[Wayne](https://buttondown.com/hillelwayne/archive/llms-are-bad-at-vibing-specifications),
[Datadog](https://www.datadoghq.com/blog/engineering/continuous-formal-spec-validation/),
[author's post, reposted](https://potibo.dev/en/post/2118416074601545968),
[aran.dev](https://aran.dev/posts/exploring-formal-verification-with-agent-skills/),
[alexop.dev](https://alexop.dev/posts/formal-verification-for-web-developers/),
[dantelearn.com](https://dantelearn.com/blog/en/posts/2026/10/pstack-tla-formal-verification).
