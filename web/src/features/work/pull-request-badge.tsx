import {
  ExternalLink,
  GitMerge,
  GitPullRequest,
  GitPullRequestClosed,
  GitPullRequestDraft,
  type LucideIcon,
} from "lucide-react"

import { useNow } from "@/hooks/use-now"
import { since } from "@/lib/time"
import { cn } from "@/lib/utils"

import { pullRequestStaleAge, type PullRequestBadgeTone, type PullRequestInfo } from "./work-state"

// Status colour tokens from web/src/index.css (Orca HostedReviewState, t3code snapshot; issue #1887).
const toneClasses: Record<PullRequestBadgeTone, string> = {
  open: "bg-done-soft text-done",
  merged: "bg-done-soft text-done",
  failing: "bg-failed-soft text-failed",
  "changes-requested": "bg-needs-you-soft text-needs-you",
  pending: "bg-running-soft text-running",
  draft: "bg-foreground/5 text-muted-foreground",
  closed: "bg-closed-soft text-closed",
}

const statusIcons: Record<NonNullable<PullRequestInfo["status"]>, LucideIcon> = {
  open: GitPullRequest,
  draft: GitPullRequestDraft,
  merged: GitMerge,
  closed: GitPullRequestClosed,
}

function tooltipText(pr: PullRequestInfo, now: number): string {
  const parts: string[] = [pr.label]
  if (pr.status) parts.push(pr.status)
  if ((pr.status === "open" || pr.status === "draft") && pr.checks && pr.checks !== "none") {
    parts.push(`checks ${pr.checks}`)
  }
  if (pr.reviewDecision) {
    parts.push(pr.reviewDecision.replaceAll("_", " "))
  }
  if (pr.readAt) {
    parts.push(`checked ${since(pr.readAt, now)}`)
  }

  return parts.join(" · ")
}

// PullRequestBadge renders "PR #N" with its live state in semantic status colours, updating via events and showing
// age when an open/draft PR's read timestamp is stale (issue #1887).
export function PullRequestBadge({
  pr,
  compact = false,
}: {
  pr: PullRequestInfo
  compact?: boolean
}) {
  const now = useNow()
  const staleAge = pullRequestStaleAge(pr, now)
  const Icon = pr.status ? statusIcons[pr.status] : GitPullRequest
  const toneClass = pr.tone ? toneClasses[pr.tone] : "bg-foreground/5 text-done"
  const details = tooltipText(pr, now)

  return (
    <a
      href={pr.url}
      target="_blank"
      rel="noreferrer"
      title={details}
      aria-label={`Open ${details}`}
      data-pr-status={pr.status}
      data-pr-tone={pr.tone}
      className={cn(
        "inline-flex shrink-0 items-center gap-1 rounded-md font-medium hover:underline",
        compact ? "h-5 px-1.5 text-2xs" : "h-6 px-2 text-xs",
        toneClass,
      )}
    >
      <Icon className="size-3 shrink-0" aria-hidden />
      <span>{pr.label}</span>
      {pr.stateLabel && <span className="opacity-90">· {pr.stateLabel}</span>}
      {!compact && staleAge && <span className="tabular-nums opacity-75">· {staleAge}</span>}
      <ExternalLink className="size-2.5 shrink-0 opacity-75" aria-hidden />
    </a>
  )
}
