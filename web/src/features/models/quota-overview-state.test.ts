import { describe, expect, it } from "vitest"

import type { Account, AccountLimits, Provider } from "@/api/generated/types.gen"

import type { Subscription } from "./models-state"
import {
  buildQuotaItems,
  bulkActionTargets,
  formatResetCountdown,
  quotaHealthSummary,
  sortQuotaItems,
} from "./quota-overview-state"

const NOW = Date.parse("2026-12-05T12:00:00Z")

function makeProvider(name: string, kind: Provider["kind"]): Provider {
  return { name, kind, models: [] } as unknown as Provider
}

function makeAccount(overrides: Partial<Account> & { id: string; label: string }): Account {
  return {
    runtime: "claude",
    status: "active",
    position: 1,
    sign_in: "active",
    created_at: "2026-11-01T00:00:00Z",
    ...overrides,
  }
}

function makeSub(name: string, kind: Provider["kind"], accounts: Account[]): Subscription {
  return {
    provider: makeProvider(name.toLowerCase(), kind),
    name,
    account: `${name} subscription`,
    runtime: accounts[0]?.runtime ?? "claude",
    accounts,
  }
}

describe("buildQuotaItems & status classification", () => {
  it("picks the limiting window and classifies healthy, low, depleted, and paused accounts", () => {
    const healthy = makeAccount({ id: "a1", label: "healthy@example.com", position: 1 })
    const low = makeAccount({ id: "a2", label: "low@example.com", position: 2 })
    const depleted = makeAccount({ id: "a3", label: "empty@example.com", position: 3 })
    const paused = makeAccount({
      id: "a4",
      label: "paused@example.com",
      status: "disabled",
      position: 4,
    })

    const sub = makeSub("Claude", "claude_subscription", [healthy, low, depleted, paused])
    const limits = new Map<string, AccountLimits | undefined>([
      [
        "a1",
        {
          windows: [
            { name: "5 hours", used_percent: 20, resets_at: "2026-12-05T15:00:00Z" },
            { name: "week", used_percent: 45, resets_at: "2026-12-10T00:00:00Z" },
          ],
        },
      ],
      [
        "a2",
        {
          windows: [{ name: "5 hours", used_percent: 80, resets_at: "2026-12-05T13:30:00Z" }],
        },
      ],
      [
        "a3",
        {
          windows: [{ name: "5 hours", used_percent: 100, resets_at: "2026-12-05T12:45:00Z" }],
        },
      ],
      [
        "a4",
        {
          windows: [{ name: "5 hours", used_percent: 10, resets_at: "2026-12-05T16:00:00Z" }],
        },
      ],
    ])

    const items = buildQuotaItems([sub], limits, new Map(), NOW)

    expect(items.map((i) => [i.account.id, i.remainingPercent, i.status])).toEqual([
      ["a1", 55, "healthy"],
      ["a2", 20, "low"],
      ["a3", 0, "depleted"],
      ["a4", 90, "paused"],
    ])
    expect(items[0]?.limitingWindow?.name).toBe("week")
    expect(items[0]?.earliestResetAt).toBe("2026-12-05T15:00:00Z")
    expect(quotaHealthSummary(items)).toEqual({
      total: 4,
      healthy: 1,
      low: 1,
      depleted: 1,
      paused: 1,
    })
  })

  it("treats an active account resting on usage_limit as depleted even without windows", () => {
    const resting = makeAccount({
      id: "a1",
      label: "resting@example.com",
      cooling_code: "usage_limit",
      cooling_until: "2026-12-05T14:00:00Z",
    })
    const sub = makeSub("Codex", "codex_subscription", [resting])
    const items = buildQuotaItems([sub], new Map(), new Map(), NOW)

    expect(items[0]?.status).toBe("depleted")
    expect(items[0]?.earliestResetAt).toBe("2026-12-05T14:00:00Z")
  })
})

describe("sortQuotaItems", () => {
  it("sorts active lowest remaining and earliest reset first in expiring mode, and keeps provider order in provider mode", () => {
    const claudeHigh = makeAccount({ id: "c1", label: "c1", position: 1 })
    const claudePaused = makeAccount({ id: "c2", label: "c2", position: 2, status: "disabled" })
    const codexLowLate = makeAccount({ id: "x1", label: "x1", runtime: "codex", position: 1 })
    const codexLowSoon = makeAccount({ id: "x2", label: "x2", runtime: "codex", position: 2 })
    const codexEmpty = makeAccount({ id: "x3", label: "x3", runtime: "codex", position: 3 })

    const subs = [
      makeSub("Claude", "claude_subscription", [claudeHigh, claudePaused]),
      makeSub("Codex", "codex_subscription", [codexLowLate, codexLowSoon, codexEmpty]),
    ]
    const limits = new Map<string, AccountLimits | undefined>([
      ["c1", { windows: [{ name: "5h", used_percent: 10, resets_at: "2026-12-05T16:00:00Z" }] }],
      ["c2", { windows: [{ name: "5h", used_percent: 95, resets_at: "2026-12-05T12:10:00Z" }] }],
      ["x1", { windows: [{ name: "5h", used_percent: 80, resets_at: "2026-12-05T15:00:00Z" }] }],
      ["x2", { windows: [{ name: "5h", used_percent: 80, resets_at: "2026-12-05T13:00:00Z" }] }],
      ["x3", { windows: [{ name: "5h", used_percent: 100, resets_at: "2026-12-05T14:00:00Z" }] }],
    ])

    const items = buildQuotaItems(subs, limits, new Map(), NOW)

    expect(sortQuotaItems(items, "provider").map((i) => i.account.id)).toEqual([
      "c1",
      "c2",
      "x1",
      "x2",
      "x3",
    ])
    expect(sortQuotaItems(items, "expiring").map((i) => i.account.id)).toEqual([
      "x3",
      "x2",
      "x1",
      "c1",
      "c2",
    ])
  })
})

describe("bulkActionTargets", () => {
  it("selects only safe eligible accounts for pause depleted and resume available", () => {
    const activeDepleted = makeAccount({ id: "act-empty", label: "act-empty", position: 1 })
    const activeLow = makeAccount({ id: "act-low", label: "act-low", position: 2 })
    const pausedReady = makeAccount({
      id: "paused-ready",
      label: "paused-ready",
      status: "disabled",
      position: 3,
    })
    const pausedStillEmpty = makeAccount({
      id: "paused-empty",
      label: "paused-empty",
      status: "disabled",
      position: 4,
    })
    const pausedWorkspaceOff = makeAccount({
      id: "paused-ws",
      label: "paused-ws",
      status: "disabled",
      off_code: "workspace_deactivated",
      position: 5,
    })
    const pausedUnloaded = makeAccount({
      id: "paused-loading",
      label: "paused-loading",
      status: "disabled",
      position: 6,
    })
    const pausedNeedsLogin = makeAccount({
      id: "paused-login",
      label: "paused-login",
      status: "disabled",
      sign_in: "login_required",
      position: 7,
    })

    const sub = makeSub("Claude", "claude_subscription", [
      activeDepleted,
      activeLow,
      pausedReady,
      pausedStillEmpty,
      pausedWorkspaceOff,
      pausedUnloaded,
      pausedNeedsLogin,
    ])
    const limits = new Map<string, AccountLimits | undefined>([
      ["act-empty", { windows: [{ name: "5h", used_percent: 100 }] }],
      ["act-low", { windows: [{ name: "5h", used_percent: 85 }] }],
      ["paused-ready", { windows: [{ name: "5h", used_percent: 20 }] }],
      ["paused-empty", { windows: [{ name: "5h", used_percent: 100 }] }],
      ["paused-ws", { windows: [{ name: "5h", used_percent: 0 }] }],
      ["paused-login", { windows: [{ name: "5h", used_percent: 0 }] }],
    ])

    const items = buildQuotaItems([sub], limits, new Map(), NOW)
    const { pauseDepleted, resumeAvailable } = bulkActionTargets(items, NOW)

    expect(pauseDepleted.map((i) => i.account.id)).toEqual(["act-empty"])
    expect(resumeAvailable.map((i) => i.account.id)).toEqual(["paused-ready"])
  })
})

describe("formatResetCountdown", () => {
  it("formats minutes, hours, days, and ignores invalid or epoch-0 timestamps", () => {
    expect(formatResetCountdown("2026-12-05T12:42:00Z", NOW)).toBe("in 42m")
    expect(formatResetCountdown("2026-12-05T15:15:00Z", NOW)).toBe("in 3h 15m")
    expect(formatResetCountdown("2026-12-05T14:00:00Z", NOW)).toBe("in 2h")
    expect(formatResetCountdown("2026-12-07T16:00:00Z", NOW)).toBe("in 2d 4h")
    expect(formatResetCountdown("2026-12-05T11:59:00Z", NOW)).toBe("Resetting soon")
    expect(formatResetCountdown("1970-01-01T00:00:00Z", NOW)).toBe("")
    expect(formatResetCountdown(undefined, NOW)).toBe("")
  })
})
