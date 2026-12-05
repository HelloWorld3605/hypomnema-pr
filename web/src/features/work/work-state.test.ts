import { expect, test } from "vitest"

import type { Dispatch } from "@/api/generated/types.gen"

import {
  boardCards,
  evidenceLink,
  needsYou,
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

// Scenario: each Task lands where it belongs: what only the owner can move on in Needs you, a failed Task of an open
// Run in its own failed column, work in flight in Working, what ended in Done.
test.each([
  ["a question to the owner", task("t", "run_1"), open, true, "you"],
  ["a failure in an open Run", task("t", "run_1", { status: "failed" }), open, false, "failed"],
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
    "a usage limit on a ready Task",
    task("t", "run_1", { status: "ready", waiting_reason: "usage_limit" }),
    open,
    false,
    "you",
  ],
  [
    "busy accounts cooling on a ready Task",
    task("t", "run_1", { status: "ready", waiting_reason: "accounts_cooling" }),
    open,
    false,
    "work",
  ],
  [
    "a gateway usage limit on a ready Task",
    task("t", "run_1", {
      status: "ready",
      waiting_reason: "no account free for acme/model-1 until 2026-12-05T15:00:00Z",
    }),
    open,
    false,
    "you",
  ],
  [
    "a usage limit failure in an open Run",
    task("t", "run_1", {
      status: "failed",
      latest_dispatch: dispatch({
        status: "failed",
        failure_class: "rate_limited",
        result: { summary: "quota exhausted", evidence: [], cooling_code: "usage_limit" },
      }),
    }),
    open,
    false,
    "you",
  ],
  [
    "a signed-out failure in an open Run",
    task("t", "run_1", {
      status: "failed",
      latest_dispatch: dispatch({ status: "failed", failure_class: "needs_auth" }),
    }),
    open,
    false,
    "you",
  ],
  [
    "a ready Task waiting on busy nodes",
    task("t", "run_1", { status: "ready", waiting_reason: "nodes_full" }),
    open,
    false,
    "work",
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

// Scenario (issue #2027): Team's needs-you badge counts only what waits on the owner, not failed Tasks that belong
// to their coordinator; usage limits and signed-out accounts stay counted as his.
test("needsYou excludes failed Tasks and keeps owner-only waits, usage limits and sign-ins", () => {
  const failedOnly = boardCards(
    board(
      [
        task("f1", "run_1", {
          status: "failed",
          latest_dispatch: dispatch({ status: "failed", failure_class: "worker_error" }),
        }),
        task("f2", "run_1", { status: "failed" }),
        task("dep", "run_1", { status: "blocked", blocked_reason: "dependency_failed" }),
      ],
      [open],
    ),
  )
  expect(needsYou(failedOnly)).toBe(0)
  expect(failedOnly.filter((c) => c.column === "failed").map((c) => c.task.id)).toEqual([
    "f1",
    "f2",
  ])

  const asking = task("ask", "run_1")
  expect(needsYou(boardCards(board([asking], [open]), [question("q1", asking)]))).toBe(1)

  const review = task("rev", "run_1", { status: "succeeded" })
  const stalled = run("run_1", {
    review_stall: {
      task_id: review.id,
      pull_request: "https://github.com/acme/widget/pull/12",
      verdict: "incorrect",
      merge_state: "BLOCKED",
      mergeable: "MERGEABLE",
      checks: "PASSING",
      waiting_for_owner: true,
    },
  })
  expect(needsYou(boardCards(board([review], [stalled])))).toBe(1)

  expect(
    needsYou(
      boardCards(
        board([task("g", "run_1", { status: "blocked", blocked_reason: "gate" })], [open]),
      ),
    ),
  ).toBe(1)
  expect(
    needsYou(
      boardCards(
        board([task("a", "run_1", { status: "blocked", blocked_reason: "needs_auth" })], [open]),
      ),
    ),
  ).toBe(1)
  expect(
    needsYou(
      boardCards(
        board([task("l", "run_1", { status: "ready", waiting_reason: "usage_limit" })], [open]),
      ),
    ),
  ).toBe(1)
  expect(
    needsYou(
      boardCards(
        board(
          [
            task("l2", "run_1", {
              status: "failed",
              latest_dispatch: dispatch({
                status: "failed",
                failure_class: "rate_limited",
                result: { summary: "quota exhausted", evidence: [], cooling_code: "usage_limit" },
              }),
            }),
          ],
          [open],
        ),
      ),
    ),
  ).toBe(1)
  expect(
    needsYou(
      boardCards(
        board([task("l3", "run_2", { status: "ready", waiting_reason: "usage_limit" })], [closed]),
      ),
    ),
  ).toBe(0)
})

// Scenario (issue #2027 P1 1): a ready Task waiting on busy accounts (waiting_reason: "accounts_cooling") or a
// plain rate_limited failure without a usage_limit cooling code does not count as needsYou; an explicit
// usage_limit wait does.
test("busy accounts_cooling does not count as needsYou while usage_limit does", () => {
  const busy = boardCards(
    board([task("busy", "run_1", { status: "ready", waiting_reason: "accounts_cooling" })], [open]),
  )
  expect(busy[0]?.column).toBe("work")
  expect(needsYou(busy)).toBe(0)

  const quota = boardCards(
    board([task("quota", "run_1", { status: "ready", waiting_reason: "usage_limit" })], [open]),
  )
  expect(quota[0]?.column).toBe("you")
  expect(needsYou(quota)).toBe(1)

  const plainRateLimit = boardCards(
    board(
      [
        task("rl", "run_1", {
          status: "failed",
          latest_dispatch: dispatch({ status: "failed", failure_class: "rate_limited" }),
        }),
      ],
      [open],
    ),
  )
  expect(plainRateLimit[0]?.column).toBe("failed")
  expect(needsYou(plainRateLimit)).toBe(0)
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
