import { expect, test } from "vitest"

import type { Dispatch } from "@/api/generated/types.gen"

import {
  boardCards,
  evidenceLink,
  pullRequest,
  pullRequestStaleAge,
  repoLabel,
  safeLink,
} from "./work-state"
import { board, question, run, task } from "./fixtures"

const open = run("run_1")
const closed = run("run_2", { status: "canceled", repo: "kl3inIT/memoryos" })

const dispatch = (m: Partial<Dispatch> = {}): Dispatch => ({
  id: "dsp_1",
  task_id: "t",
  node_id: "nod_1",
  status: "running",
  epoch: 1,
  created_at: "2026-11-09T10:00:00Z",
  updated_at: "2026-11-09T10:00:00Z",
  ...m,
})

// Scenario: each Task lands where the owner should look: what only the owner can move on in Needs you, work in
// flight in Working, what ended in Done.
test.each([
  ["a question to the owner", task("t", "run_1"), open, true, "you"],
  ["a failure in an open Run", task("t", "run_1", { status: "failed" }), open, false, "you"],
  ["a failure in a canceled Run", task("t", "run_2", { status: "failed" }), closed, false, "done"],
  [
    "a stop for a decision",
    task("t", "run_1", { status: "blocked", blocked_reason: "gate" }),
    open,
    false,
    "you",
  ],
  [
    "a missing login",
    task("t", "run_1", { status: "blocked", blocked_reason: "needs_auth" }),
    open,
    false,
    "you",
  ],
  [
    "a failed dependency",
    task("t", "run_1", { status: "blocked", blocked_reason: "dependency_failed" }),
    open,
    false,
    "work",
  ],
  ["a running worker", task("t", "run_1"), open, false, "work"],
  ["a Task waiting to start", task("t", "run_1", { status: "pending" }), open, false, "work"],
  ["a success", task("t", "run_1", { status: "succeeded" }), open, false, "done"],
] as const)("%s goes to %s", (_, t, r, asks, want) => {
  const [card] = boardCards(board([t], [r]), asks ? [question("q", t)] : [])

  expect(card?.column).toBe(want)
})

test("only the review at the cap is a waiting-for-you item", () => {
  const review = task("review", "run_1", {
    status: "succeeded",
    result: "Verdict: incorrect\n[P1] Data is lost.",
  })
  const earlier = task("earlier", "run_1", { status: "succeeded" })
  const stalled = run("run_1", {
    review_stall: {
      task_id: review.id,
      pull_request: "https://github.com/owner/repo/pull/840",
      verdict: "incorrect",
      merge_state: "BLOCKED",
      mergeable: "MERGEABLE",
      checks: "PASSING",
      waiting_for_owner: true,
    },
  })
  const cards = boardCards(board([earlier, review], [stalled]))

  expect(cards.map((card) => card.column)).toEqual(["done", "you"])
  expect(cards.find((card) => card.column === "you")?.task.result).toContain("[P1] Data is lost.")
})

// Scenario: a question to pi shows on its card but does not wait for the owner; an answered one shows nowhere.
test("only an open question to the owner waits for the owner", () => {
  const t1 = task("t1", "run_1")
  const t2 = task("t2", "run_1")
  const cards = boardCards(board([t1, t2], [open]), [
    question("q1", t1, { addressed_to: "coordinator" }),
    question("q2", t2, { status: "answered" }),
  ])

  expect(cards.map((c) => c.column)).toEqual(["work", "work"])
  expect(cards[0]?.piQuestion?.id).toBe("q1")
  expect(cards[1]?.question).toBeUndefined()
})

// Scenario: a card names its machine and its runtime, the runtime from the Task or else from its profile.
test("a card names its machine and runtime", () => {
  const t = task("t", "run_1", { latest_dispatch: dispatch() })
  const [card] = boardCards(
    board([t], [open]),
    [],
    [{ id: "nod_1", name: "aioffice-app" } as never],
    [{ name: "implementer", runtime: "codex" } as never],
  )

  expect(card?.node).toBe("aioffice-app")
  expect(card?.runtime).toBe("codex")
})

// Scenario: the Task's agent was out of quota and a fallback ran it (issue #171): the card shows the CLI that
// ran, not the one the Task asked for.
test("a card of a Task that ran under a fallback shows the fallback's runtime", () => {
  const t = task("t", "run_1", {
    latest_dispatch: dispatch({ profile_version_id: "pfv_codex", fallback_for: "implementer" }),
  })
  const [card] = boardCards(
    board([t], [open]),
    [],
    [],
    [
      { name: "implementer", runtime: "claude", version_id: "pfv_impl" } as never,
      { name: "codex-worker", runtime: "codex", version_id: "pfv_codex" } as never,
    ],
  )

  expect(card?.runtime).toBe("codex")
})

test("a pull request is named by its number", () => {
  const t = task("t", "run_1", {
    latest_dispatch: dispatch({
      status: "succeeded",
      result: {
        summary: "done",
        evidence: [{ kind: "pull_request", ref: "https://github.com/o/r/pull/63" }],
      },
    }),
  })

  expect(pullRequest(t)).toEqual({ url: "https://github.com/o/r/pull/63", label: "PR #63" })
  expect(pullRequest(task("u", "run_1"))).toBeUndefined()
})

// Scenario: a worker reports its pull request as its instructions ask, owner/repo#N. The card and the panel link
// it on GitHub; the same text as another kind of evidence, or with anything added, is not a link.
test("a pull request given as owner/repo#N is linked", () => {
  const t = task("t", "run_1", {
    latest_dispatch: dispatch({
      status: "succeeded",
      result: {
        summary: "done",
        evidence: [{ kind: "pull_request", ref: "kl3inIT/hypomnema#78" }],
      },
    }),
  })

  expect(pullRequest(t)).toEqual({
    url: "https://github.com/kl3inIT/hypomnema/pull/78",
    label: "PR #78",
  })
  expect(evidenceLink("commit", "kl3inIT/hypomnema#78")).toBeUndefined()
  expect(evidenceLink("pull_request", "kl3inIT/hypomnema#78/../x")).toBeUndefined()
  expect(evidenceLink("pull_request", "javascript:alert(1)#1")).toBeUndefined()
})

// Scenario: a worker on the company's GitLab reports its merge request by its URL. It reads as a pull request
// with its number, and its Run's repository shows its host; a repository on github.com shows as before.
test("a GitLab merge request reads as a pull request", () => {
  const t = task("t", "run_1", {
    latest_dispatch: dispatch({
      status: "succeeded",
      result: {
        summary: "done",
        evidence: [
          {
            kind: "pull_request",
            ref: "https://gitlab.company.example/team/platform/api/-/merge_requests/12",
          },
        ],
      },
    }),
  })

  expect(pullRequest(t)).toEqual({
    url: "https://gitlab.company.example/team/platform/api/-/merge_requests/12",
    label: "PR #12",
  })
  expect(repoLabel({ repo: "team/platform/api", repo_host: "gitlab.company.example" })).toBe(
    "gitlab.company.example/team/platform/api",
  )
  expect(repoLabel({ repo: "kl3inIT/hypomnema", repo_host: "github.com" })).toBe(
    "kl3inIT/hypomnema",
  )
  expect(repoLabel({ repo: "kl3inIT/hypomnema" })).toBe("kl3inIT/hypomnema")
  expect(repoLabel({})).toBe("")
})

// Scenario: a worker reports a link that would run script or is not a link; it is never made a link.
test.each(["javascript:alert(1)//pull/1", "data:text/html,x", "not a url"])(
  "%s is not a link",
  (ref) => {
    const t = task("t", "run_1", {
      latest_dispatch: dispatch({
        status: "succeeded",
        result: { summary: "done", evidence: [{ kind: "pull_request", ref }] },
      }),
    })

    expect(pullRequest(t)).toBeUndefined()
    expect(safeLink(ref)).toBeUndefined()
  },
)

// Scenario (issue #1887): when task.pull_request is present from control plane polling, pullRequest() returns the
// live HostedReviewState badge shape (open, draft, merged, closed; checks; review decision; read_at) and
// pullRequestStaleAge() flags open/draft PRs not read for >= 5 minutes while ignoring terminal states.
test("pullRequest maps polled state and pullRequestStaleAge flags stale open PRs", () => {
  const url = "https://github.com/kl3inIT/hypomnema/pull/78"
  const now = new Date("2026-12-04T10:10:00Z").getTime()

  const failing = pullRequest(
    task("t1", "run_1", {
      pull_request: {
        url,
        number: 78,
        status: "open",
        checks: "failing",
        review_decision: "changes_requested",
        read_at: "2026-12-04T10:09:00Z",
      },
    }),
  )
  expect(failing).toEqual({
    url,
    label: "PR #78",
    status: "open",
    checks: "failing",
    reviewDecision: "changes_requested",
    readAt: "2026-12-04T10:09:00Z",
    stateLabel: "checks failing",
    tone: "failing",
  })
  expect(pullRequestStaleAge(failing!, now)).toBeUndefined()

  const staleDraft = pullRequest(
    task("t2", "run_1", {
      pull_request: {
        url,
        number: 78,
        status: "draft",
        checks: "none",
        read_at: "2026-12-04T10:00:00Z",
      },
    }),
  )
  expect(staleDraft?.stateLabel).toBe("draft")
  expect(staleDraft?.tone).toBe("draft")
  expect(pullRequestStaleAge(staleDraft!, now)).toBe("10m ago")

  const mergedOld = pullRequest(
    task("t3", "run_1", {
      pull_request: {
        url,
        number: 78,
        status: "merged",
        checks: "passing",
        read_at: "2026-12-04T08:00:00Z",
      },
    }),
  )
  expect(mergedOld?.stateLabel).toBe("merged")
  expect(mergedOld?.tone).toBe("merged")
  expect(pullRequestStaleAge(mergedOld!, now)).toBeUndefined()

  const closed = pullRequest(
    task("t4", "run_1", {
      pull_request: {
        url,
        number: 78,
        status: "closed",
        checks: "none",
      },
    }),
  )
  expect(closed?.stateLabel).toBe("closed")
  expect(closed?.tone).toBe("closed")
})
