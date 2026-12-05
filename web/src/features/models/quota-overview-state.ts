import type {
  Account,
  AccountLimitWindow,
  AccountLimits,
  Provider,
} from "@/api/generated/types.gen"

import { type Subscription, type Tone, usageLimitRest } from "./models-state"

// Pure state logic for the Cross-Provider Quota Health Overview, learned from OmniRoute's
// ProviderLimits/healthOverview.ts + availabilityDisplay.ts and 9router-go's quota/types.ts.

// Aligns with Beszel's meterTone warn threshold (65% used => 35% remaining) in web/src/lib/meter-tone.ts.
const LOW_REMAINING_THRESHOLD = 35

export type QuotaHealthStatus = "healthy" | "low" | "depleted" | "paused"

export type QuotaSortMode = "expiring" | "provider"

export type QuotaHealthItem = {
  account: Account
  provider: Provider
  providerName: string
  providerIndex: number
  limits?: AccountLimits
  loading: boolean
  remainingPercent: number | null
  limitingWindow?: AccountLimitWindow
  earliestResetAt?: string
  earliestResetMs: number | null
  status: QuotaHealthStatus
}

export type QuotaHealthSummary = {
  total: number
  healthy: number
  low: number
  depleted: number
  paused: number
}

function clampPercent(value: number): number {
  if (!Number.isFinite(value)) return 0
  return Math.max(0, Math.min(100, value))
}

function parseValidTime(iso: string | undefined): number | null {
  if (!iso) return null
  const ms = new Date(iso).getTime()
  if (!Number.isFinite(ms) || ms <= 0) return null
  return ms
}

function pickLimitingWindow(windows: AccountLimitWindow[]): AccountLimitWindow | undefined {
  if (windows.length === 0) return undefined

  let best = windows[0]!
  let bestRemaining = clampPercent(100 - best.used_percent)
  let bestReset = parseValidTime(best.resets_at) ?? Number.POSITIVE_INFINITY

  for (let i = 1; i < windows.length; i += 1) {
    const candidate = windows[i]!
    const remaining = clampPercent(100 - candidate.used_percent)
    const reset = parseValidTime(candidate.resets_at) ?? Number.POSITIVE_INFINITY

    if (remaining < bestRemaining || (remaining === bestRemaining && reset < bestReset)) {
      best = candidate
      bestRemaining = remaining
      bestReset = reset
    }
  }

  return best
}

function pickEarliestReset(
  windows: AccountLimitWindow[],
  account: Account,
  now: number,
): { iso?: string; ms: number | null } {
  let earliestMs = Number.POSITIVE_INFINITY
  let earliestIso: string | undefined

  for (const w of windows) {
    const ms = parseValidTime(w.resets_at)
    if (ms !== null && ms < earliestMs) {
      earliestMs = ms
      earliestIso = w.resets_at
    }
  }

  if (earliestIso !== undefined) {
    return { iso: earliestIso, ms: earliestMs }
  }

  const coolingMs = parseValidTime(account.cooling_until)
  if (coolingMs !== null && coolingMs > now) {
    return { iso: account.cooling_until, ms: coolingMs }
  }

  return { iso: undefined, ms: null }
}

function isCooling(account: Account, now: number): boolean {
  const ms = parseValidTime(account.cooling_until)
  return ms !== null && ms > now
}

function quotaHealthStatus(
  account: Account,
  remainingPercent: number | null,
  now = Date.now(),
): QuotaHealthStatus {
  if (account.status === "disabled") return "paused"
  if ((remainingPercent !== null && remainingPercent <= 0) || usageLimitRest(account, now)) {
    return "depleted"
  }
  if (
    (remainingPercent !== null && remainingPercent <= LOW_REMAINING_THRESHOLD) ||
    isCooling(account, now)
  ) {
    return "low"
  }
  return "healthy"
}

export function buildQuotaItems(
  subscriptions: Subscription[],
  limitsByAccountId: ReadonlyMap<string, AccountLimits | undefined>,
  loadingByAccountId: ReadonlyMap<string, boolean>,
  now = Date.now(),
): QuotaHealthItem[] {
  const items: QuotaHealthItem[] = []

  subscriptions.forEach((subscription, providerIndex) => {
    for (const account of subscription.accounts) {
      const limits = limitsByAccountId.get(account.id)
      const windows = limits?.windows ?? []
      const limitingWindow = pickLimitingWindow(windows)
      const remainingPercent =
        limitingWindow !== undefined
          ? Math.round(clampPercent(100 - limitingWindow.used_percent))
          : null
      const earliest = pickEarliestReset(windows, account, now)

      items.push({
        account,
        provider: subscription.provider,
        providerName: subscription.name,
        providerIndex,
        limits,
        loading: loadingByAccountId.get(account.id) ?? false,
        remainingPercent,
        limitingWindow,
        earliestResetAt: earliest.iso,
        earliestResetMs: earliest.ms,
        status: quotaHealthStatus(account, remainingPercent, now),
      })
    }
  })

  return items
}

// sortQuotaItems orders accounts either by provider order or by urgency (active lowest remaining % and earliest
// reset first, paused accounts last), following 9router-go's sortVisibleConnections expiring-first mode.
export function sortQuotaItems(items: QuotaHealthItem[], mode: QuotaSortMode): QuotaHealthItem[] {
  if (mode === "provider") {
    return [...items].sort(
      (a, b) => a.providerIndex - b.providerIndex || a.account.position - b.account.position,
    )
  }

  return [...items].sort((a, b) => {
    const pausedDiff = (a.status === "paused" ? 1 : 0) - (b.status === "paused" ? 1 : 0)
    if (pausedDiff !== 0) return pausedDiff

    const remA = a.remainingPercent ?? Number.POSITIVE_INFINITY
    const remB = b.remainingPercent ?? Number.POSITIVE_INFINITY
    if (remA !== remB) return remA - remB

    const resetA = a.earliestResetMs ?? Number.POSITIVE_INFINITY
    const resetB = b.earliestResetMs ?? Number.POSITIVE_INFINITY
    if (resetA !== resetB) return resetA - resetB

    return a.providerIndex - b.providerIndex || a.account.position - b.account.position
  })
}

// bulkActionTargets selects accounts eligible for the two bulk actions from 9router-go's QuotaTrackerView:
// - pauseDepleted: active accounts at 0% remaining or resting on a usage limit.
// - resumeAvailable: paused accounts that have quota again and were not disabled for a hard cause (off_code,
//   missing/refused sign-in, or verification).
export function bulkActionTargets(
  items: QuotaHealthItem[],
  now = Date.now(),
): { pauseDepleted: QuotaHealthItem[]; resumeAvailable: QuotaHealthItem[] } {
  const pauseDepleted: QuotaHealthItem[] = []
  const resumeAvailable: QuotaHealthItem[] = []

  for (const item of items) {
    const { account, limits, remainingPercent, status } = item

    if (account.status === "active" && status === "depleted") {
      pauseDepleted.push(item)
      continue
    }

    if (account.status !== "disabled") continue
    if (account.off_code) continue
    if (account.sign_in === "login_required" || account.sign_in === "no_tokens") continue
    if (account.verification) continue
    if (!limits) continue

    const hasWindowQuota = remainingPercent !== null && remainingPercent > 0
    const noWindowProviderAvailable =
      limits.unavailable === "not_given" &&
      !(account.cooling_code === "usage_limit" && isCooling(account, now))

    if (hasWindowQuota || noWindowProviderAvailable) {
      resumeAvailable.push(item)
    }
  }

  return { pauseDepleted, resumeAvailable }
}

export function quotaStatusBadge(status: QuotaHealthStatus): { label: string; tone: Tone } {
  switch (status) {
    case "healthy":
      return { label: "Healthy", tone: "success" }
    case "low":
      return { label: "Low", tone: "warning" }
    case "depleted":
      return { label: "Depleted", tone: "destructive" }
    case "paused":
      return { label: "Paused", tone: "outline" }
  }
}

export function quotaHealthSummary(items: QuotaHealthItem[]): QuotaHealthSummary {
  const summary: QuotaHealthSummary = {
    total: items.length,
    healthy: 0,
    low: 0,
    depleted: 0,
    paused: 0,
  }

  for (const item of items) {
    summary[item.status] += 1
  }

  return summary
}

// formatResetCountdown formats the remaining duration until a window reset, learned from 9router-go's
// formatResetTime (quota/types.ts:309-330).
export function formatResetCountdown(iso: string | undefined, now = Date.now()): string {
  const ms = parseValidTime(iso)
  if (ms === null) return ""

  const diffMs = ms - now
  if (diffMs <= 0) return "Resetting soon"

  const totalMinutes = Math.ceil(diffMs / 60_000)
  if (totalMinutes < 60) return `in ${totalMinutes}m`

  const totalHours = Math.floor(totalMinutes / 60)
  const remMinutes = totalMinutes % 60
  if (totalHours < 24) {
    return remMinutes > 0 ? `in ${totalHours}h ${remMinutes}m` : `in ${totalHours}h`
  }

  const days = Math.floor(totalHours / 24)
  const remHours = totalHours % 24
  return remHours > 0 ? `in ${days}d ${remHours}h` : `in ${days}d`
}
