import { render, screen } from "@testing-library/react"
import { afterEach, describe, expect, test, vi } from "vitest"

import { PullRequestBadge } from "./pull-request-badge"

afterEach(() => {
  vi.useRealTimers()
})

describe("PullRequestBadge", () => {
  test("renders PR number, state label, semantic tone, and stale age when open PR is old", () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date("2026-12-04T10:15:00Z"))

    render(
      <PullRequestBadge
        pr={{
          url: "https://github.com/kl3inIT/hypomnema/pull/78",
          label: "PR #78",
          status: "open",
          checks: "failing",
          reviewDecision: "changes_requested",
          readAt: "2026-12-04T10:05:00Z",
          stateLabel: "checks failing",
          tone: "failing",
        }}
      />,
    )

    const link = screen.getByRole("link", { name: /PR #78/ })
    expect(link).toHaveAttribute("href", "https://github.com/kl3inIT/hypomnema/pull/78")
    expect(link).toHaveAttribute("data-pr-status", "open")
    expect(link).toHaveAttribute("data-pr-tone", "failing")
    expect(link).toHaveTextContent("PR #78")
    expect(link).toHaveTextContent("checks failing")
    expect(link).toHaveTextContent("10m ago")
  })

  test("omits stale age for merged PRs even when read long ago", () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date("2026-12-04T15:00:00Z"))

    render(
      <PullRequestBadge
        pr={{
          url: "https://github.com/kl3inIT/hypomnema/pull/99",
          label: "PR #99",
          status: "merged",
          checks: "passing",
          readAt: "2026-12-04T10:00:00Z",
          stateLabel: "merged",
          tone: "merged",
        }}
      />,
    )

    const link = screen.getByRole("link", { name: /PR #99/ })
    expect(link).toHaveAttribute("data-pr-status", "merged")
    expect(link).toHaveTextContent("PR #99")
    expect(link).toHaveTextContent("merged")
    expect(link).not.toHaveTextContent("5h ago")
  })
})
