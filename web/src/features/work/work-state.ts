import type {
  Node,
  Profile,
  PullRequestChecks,
  PullRequestReviewDecision,
  PullRequestStatus,
  Question,
  Run,
  TaskBoard,
  TaskDetail,
} from "@/api/generated/types.gen"
import { since } from "@/lib/time"

// The work in flight, after Orca's agent dashboard (MIT, Copyright (c) 2026 Lovecast Inc.,
// https://github.com/stablyai/orca,
// src/renderer/src/components/dashboard/dashboard-card-bucket.ts): every Task falls in one of four columns, and
// what waits for the owner comes first. Columns are by status because workers live for one Task; a free canvas
// (Omnigent) or teams (OpenMausBot) would need places kept for cards that come and go.

type Column = "you" | "failed" | "work" | "done"

export type Card = {
  task: TaskDetail
  run: Run
  column: Column
  // A question from this Task's worker to the owner, open.
  question?: Question
  // A question from this Task's worker to the coordinator, open: shown, answered by pi.
  piQuestion?: Question
  runtime: string
  node?: string
  // Pending or ready: waits for its dependencies or for a free slot on a machine.
  queued: boolean
}

// waitingOnUsageLimit reports whether a ready Task waits because every account or model on its chain reached a
// usage limit (orchestration/placement.go allCoolingOnUsageLimit -> "usage_limit", gateway_cooling.go ->
// "no account free for ..."): only the owner can add or switch an account or clear a recovered limit (t3code
// Sidebar.logic.ts:1016-1018,1062-1069; OpenMausBot shared/today.ts:34-37). Accounts merely busy running native
// workers report "accounts_cooling" and stay in "work".
function waitingOnUsageLimit(task: TaskDetail): boolean {
  const first = task.waiting_reason?.split("\n", 1)[0]
  if (!first) return false

  return first === "usage_limit" || first.startsWith("no account free for ")
}

// ownerOnlyFailure reports whether a failed Task ended for a reason only the owner can fix: a usage limit or an
// account that needs sign-in again (t3code Sidebar.logic.ts:1016-1018; OpenMausBot shared/today.ts:32-37).
// Reads failure_class and latest_dispatch.result.cooling_code (orchestration/dispatch_types.go).
function ownerOnlyFailure(task: TaskDetail): boolean {
  const failureClass = task.latest_dispatch?.failure_class
  const coolingCode = task.latest_dispatch?.result?.cooling_code

  return (
    failureClass === "usage_limit" ||
    failureClass === "needs_auth" ||
    coolingCode === "usage_limit" ||
    coolingCode === "auth"
  )
}

// columnOf places a Task. Only what waits on the owner goes in "you": an open question to him, a review stall
// waiting for him, an owner-only block (other than dependency_failed), a usage limit, or an account needing sign-in
// again (Orca agent-list-status.ts:35-37; t3code Sidebar.logic.ts:1016-1018,1058-1070; OpenClaw
// app-sidebar-session-navigation-logic.ts:653-655; OpenMausBot shared/today.ts:30-44). A failed Task of an open Run
// goes to its own "failed" column: visible on the Team page, handled by its coordinator, not counted in needsYou.
function columnOf(task: TaskDetail, run: Run, question?: Question): Column {
  if (question) return "you"
  if (run.review_stall?.waiting_for_owner && run.review_stall.task_id === task.id) return "you"

  switch (task.status) {
    case "failed":
      if (run.status !== "open") return "done"
      return ownerOnlyFailure(task) ? "you" : "failed"
    case "blocked":
      return task.blocked_reason === "dependency_failed" ? "work" : "you"
    case "ready":
      return run.status === "open" && waitingOnUsageLimit(task) ? "you" : "work"
    case "succeeded":
    case "canceled":
      return "done"
    default:
      return "work"
  }
}

export function boardCards(
  board: TaskBoard,
  questions: Question[] = [],
  nodes: Node[] = [],
  profiles: Profile[] = [],
): Card[] {
  const runs = new Map(board.runs.map((r) => [r.id, r]))
  const nodeNames = new Map(nodes.map((n) => [n.id, n.name]))
  const runtimes = new Map(profiles.map((p) => [p.name, p.runtime]))
  const byVersion = new Map(profiles.map((p) => [p.version_id, p.runtime]))
  const asked = new Map<string, Question>()
  const askedPi = new Map<string, Question>()

  for (const q of questions) {
    if (q.status !== "open") continue
    ;(q.addressed_to === "owner" ? asked : askedPi).set(q.task_id, q)
  }

  const cards: Card[] = []

  for (const task of board.data) {
    const run = runs.get(task.run_id)
    if (!run) continue

    const question = asked.get(task.id)
    const nodeId = task.latest_dispatch?.node_id

    cards.push({
      task,
      run,
      column: columnOf(task, run, question),
      question,
      piQuestion: askedPi.get(task.id),
      runtime: runtimeOf(task, runtimes, byVersion),
      node: nodeId ? (nodeNames.get(nodeId) ?? nodeId) : undefined,
      queued: task.status === "pending" || task.status === "ready",
    })
  }

  return cards
}

// runtimeOf is the CLI a Task's worker runs. A Task that ran under a fallback of its agent shows that agent's CLI
// (issue #171): the one whose current version the Dispatch ran with, the Task's own when that version has been
// replaced since. runtimes and byVersion map a profile's name and its version's id to its runtime.
export function runtimeOf(
  task: TaskDetail,
  runtimes: Map<string, string>,
  byVersion: Map<string, string> = new Map(),
): string {
  return (
    task.latest_dispatch?.runtime ||
    task.runtime ||
    (task.latest_dispatch?.fallback_for &&
      byVersion.get(task.latest_dispatch.profile_version_id ?? "")) ||
    runtimes.get(task.profile) ||
    ""
  )
}

export function needsYou(cards: Card[]) {
  return cards.filter((c) => c.column === "you").length
}

// stopping says whether the owner asked a Task to stop and it has not ended yet: its worker is being stopped, as
// t3code says "Stopping" until the provider stops (ThreadActivityBanners.tsx, runStopNowItem; issue #687).
export function stopping(task: TaskDetail): boolean {
  return !!task.cancel_requested_at && !["succeeded", "failed", "canceled"].includes(task.status)
}

export type PullRequestBadgeTone =
  | "open"
  | "draft"
  | "merged"
  | "closed"
  | "failing"
  | "changes-requested"
  | "pending"

export type PullRequestInfo = {
  url: string
  label: string
  status?: PullRequestStatus
  checks?: PullRequestChecks
  reviewDecision?: PullRequestReviewDecision
  readAt?: string
  stateLabel?: string
  tone?: PullRequestBadgeTone
}

// staleAfterMs is how old a last-read timestamp on an open/draft PR must be before its age is shown as stale:
// the control plane polls open pull requests every 60 s, so 5 min means several passes missed.
const staleAfterMs = 5 * 60_000

// pullRequestStaleAge returns a human-readable relative age (e.g. "10m ago") when an open or draft pull request's
// state has not been refreshed within staleAfterMs; terminal (merged/closed) pull requests are never stale.
export function pullRequestStaleAge(pr: PullRequestInfo, now: number): string | undefined {
  if (!pr.readAt || (pr.status !== "open" && pr.status !== "draft")) return undefined
  const readMs = new Date(pr.readAt).getTime()
  if (Number.isNaN(readMs) || now - readMs < staleAfterMs) return undefined

  return since(pr.readAt, now)
}

function pullRequestBadgeState(
  status: PullRequestStatus,
  checks: PullRequestChecks,
  reviewDecision?: PullRequestReviewDecision,
): { stateLabel: string; tone: PullRequestBadgeTone } {
  switch (status) {
    case "merged":
      return { stateLabel: "merged", tone: "merged" }
    case "closed":
      return { stateLabel: "closed", tone: "closed" }
    case "draft":
      return checks === "failing"
        ? { stateLabel: "draft · checks failing", tone: "failing" }
        : { stateLabel: "draft", tone: "draft" }
    case "open":
      if (checks === "failing") return { stateLabel: "checks failing", tone: "failing" }
      if (reviewDecision === "changes_requested") {
        return { stateLabel: "changes requested", tone: "changes-requested" }
      }
      if (checks === "pending") return { stateLabel: "checks pending", tone: "pending" }
      if (reviewDecision === "approved") return { stateLabel: "approved", tone: "open" }
      if (checks === "passing") return { stateLabel: "open · checks passing", tone: "open" }

      return { stateLabel: "open", tone: "open" }
  }
}

// pullRequest is the pull request of a Task: prefers the control plane's polled live state (task.pull_request),
// falling back to the worker's latest Dispatch evidence. Only http(s) links are kept.
export function pullRequest(task: TaskDetail): PullRequestInfo | undefined {
  if (task.pull_request) {
    const url = safeLink(task.pull_request.url)
    if (url) {
      const n =
        task.pull_request.number ||
        Number(/\/(?:pull|merge_requests)\/(\d+)/.exec(new URL(url).pathname)?.[1] ?? 0)
      const label = n > 0 ? `PR #${n}` : "PR"
      const { stateLabel, tone } = pullRequestBadgeState(
        task.pull_request.status,
        task.pull_request.checks,
        task.pull_request.review_decision,
      )

      return {
        url,
        label,
        status: task.pull_request.status,
        checks: task.pull_request.checks,
        reviewDecision: task.pull_request.review_decision,
        readAt: task.pull_request.read_at,
        stateLabel,
        tone,
      }
    }
  }

  const ref = task.latest_dispatch?.result?.evidence.find((e) => e.kind === "pull_request")?.ref
  const url = evidenceLink("pull_request", ref)
  if (!url) return undefined

  // GitHub's /pull/N and GitLab's /-/merge_requests/N; both are a pull request here (docs/glossary.md).
  const n = /\/(?:pull|merge_requests)\/(\d+)/.exec(new URL(url).pathname)?.[1]

  return { url, label: n ? `PR #${n}` : "PR" }
}

// repoLabel is a Run's repository as it is shown: its path, with its host in front when that is not github.com.
export function repoLabel(run: { repo?: string; repo_host?: string }): string {
  if (!run.repo) return ""

  return run.repo_host && run.repo_host !== "github.com" ? `${run.repo_host}/${run.repo}` : run.repo
}

// A pull request as a worker reports it (its instructions ask for owner/repo#N): the repositories are GitHub's.
const shortPullRequest = /^([\w.-]+)\/([\w.-]+)#(\d+)$/

// evidenceLink is where a piece of evidence leads: a pull request given as owner/repo#N on GitHub, else the ref
// itself when it is an http(s) URL. Other text has no link.
export function evidenceLink(kind: string, ref: string | undefined): string | undefined {
  const short = kind === "pull_request" ? shortPullRequest.exec(ref ?? "") : null
  if (short) return `https://github.com/${short[1]}/${short[2]}/pull/${short[3]}`

  return safeLink(ref)
}

// safeLink returns ref as an http(s) URL, or undefined for any other scheme or text.
export function safeLink(ref: string | undefined): string | undefined {
  if (!ref) return undefined

  try {
    const url = new URL(ref)

    return url.protocol === "https:" || url.protocol === "http:" ? url.href : undefined
  } catch {
    return undefined
  }
}
