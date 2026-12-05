import { expect, test } from "vitest"

// The Orca plugin's port of the "you" column (issue #1061): Orca loads only a plugin's own files, so the rule is
// copied there, and this keeps the copy the same as columnOf.
import { waitingFor } from "../../../../orca/src/waiting"
import { board, question, run, task } from "./fixtures"
import { boardCards } from "./work-state"

const open = run("run_1")
const closed = run("run_2", { status: "canceled" })
const stalled = run("run_3", {
  review_stall: {
    task_id: "review",
    pull_request: "https://github.com/owner/repo/pull/840",
    verdict: "incorrect",
    merge_state: "BLOCKED",
    mergeable: "MERGEABLE",
    checks: "PASSING",
    waiting_for_owner: true,
  },
})

const asking = task("asking", "run_1")
const toPi = task("to-pi", "run_1")
const answered = task("answered", "run_1")
const tasks = [
  asking,
  toPi,
  answered,
  task("failed", "run_1", { status: "failed" }),
  task("failed-closed", "run_2", { status: "failed" }),
  task("busy-cooling", "run_1", { status: "ready", waiting_reason: "accounts_cooling" }),
  task("limited-ready", "run_1", { status: "ready", waiting_reason: "usage_limit" }),
  task("limited-failed", "run_1", {
    status: "failed",
    latest_dispatch: {
      id: "dsp_lim",
      task_id: "limited-failed",
      node_id: "nod_1",
      status: "failed",
      failure_class: "rate_limited",
      result: { summary: "quota exhausted", evidence: [], cooling_code: "usage_limit" },
      epoch: 1,
      created_at: "2026-11-09T10:00:00Z",
      updated_at: "2026-11-09T10:00:00Z",
    },
  }),
  task("plain-rate-limited", "run_1", {
    status: "failed",
    latest_dispatch: {
      id: "dsp_rl",
      task_id: "plain-rate-limited",
      node_id: "nod_1",
      status: "failed",
      failure_class: "rate_limited",
      epoch: 1,
      created_at: "2026-11-09T10:00:00Z",
      updated_at: "2026-11-09T10:00:00Z",
    },
  }),
  task("gate", "run_1", { status: "blocked", blocked_reason: "gate" }),
  task("login", "run_1", { status: "blocked", blocked_reason: "needs_auth" }),
  task("unknown", "run_1", { status: "blocked", blocked_reason: "dispatch_unknown" }),
  task("dependency", "run_1", { status: "blocked", blocked_reason: "dependency_failed" }),
  task("running", "run_1"),
  task("pending", "run_1", { status: "pending" }),
  task("succeeded", "run_1", { status: "succeeded" }),
  task("review", "run_3", { status: "succeeded" }),
  task("earlier", "run_3", { status: "succeeded" }),
  task("orphan", "run_9", { status: "failed" }),
]
const questions = [
  question("q1", asking),
  question("q2", toPi, { addressed_to: "coordinator" }),
  question("q3", answered, { status: "answered" }),
]

// Scenario: the plugin tells the owner of exactly the Tasks the Work page puts in its "you" column.
test("the plugin waits on the Tasks the Work page puts in its you column", () => {
  const b = board(tasks, [open, closed, stalled])
  const you = boardCards(b, questions)
    .filter((c) => c.column === "you")
    .map((c) => c.task.id)

  expect(waitingFor(b, questions).map((i) => i.taskId)).toEqual(you)
  expect(you).toEqual([
    "asking",
    "limited-ready",
    "limited-failed",
    "gate",
    "login",
    "unknown",
    "review",
  ])
})

// Scenario (issue #2027 P1 1): busy accounts_cooling waits are not owner-only in either web or Orca;
// explicit usage_limit waits are.
test("both web and Orca exclude busy accounts_cooling and include usage_limit", () => {
  const b = board(
    [
      task("busy-agy", "run_1", { status: "ready", waiting_reason: "accounts_cooling" }),
      task("quota-agy", "run_1", { status: "ready", waiting_reason: "usage_limit" }),
    ],
    [open],
  )
  const webYou = boardCards(b)
    .filter((c) => c.column === "you")
    .map((c) => c.task.id)
  const orcaYou = waitingFor(b).map((i) => i.taskId)

  expect(webYou).toEqual(["quota-agy"])
  expect(orcaYou).toEqual(["quota-agy"])
})
