import { describe, expect, it } from "vitest"

import type { GatewayRequest, GatewayUsage } from "@/api/generated/types.gen"

import {
  buildRequestCopyText,
  computeRequestsSignature,
  coolingCodeLabel,
  countActiveRequestFilters,
  deriveRequestFilterOptions,
  emptyRequestLogsFilter,
  getResilienceBadges,
  hasActiveRequestFilters,
  resolveInitialVisibility,
  shouldAutoRefresh,
} from "./request-logs-state"

function makeRequest(overrides: Partial<GatewayRequest> = {}): GatewayRequest {
  return {
    id: "gwu_1",
    created_at: "2026-12-05T03:00:00Z",
    key_id: "gwk_1",
    key_name: "pi",
    model: "sol",
    provider: "claude-subscription",
    upstream_model: "claude-sonnet-5-5",
    stream: true,
    attempts: 1,
    outcome: "ok",
    status: 200,
    prompt_tokens: 120,
    cached_tokens: 40,
    completion_tokens: 80,
    reasoning_tokens: 0,
    cache_write_tokens: 0,
    cache_write_1h_tokens: 0,
    estimated: false,
    source: "gateway",
    duration_ms: 1400,
    ...overrides,
  }
}

describe("request log filter helpers", () => {
  it("counts and detects active filters", () => {
    expect(hasActiveRequestFilters(emptyRequestLogsFilter)).toBe(false)
    expect(countActiveRequestFilters(emptyRequestLogsFilter)).toBe(0)

    const whitespaceSearch = { ...emptyRequestLogsFilter, search: "   " }
    expect(hasActiveRequestFilters(whitespaceSearch)).toBe(false)

    const active = {
      status: "failed" as const,
      source: "all" as const,
      provider: "openai",
      model: "sol",
      keyId: "gwk_1",
      accountId: "",
      search: "timeout",
    }
    expect(hasActiveRequestFilters(active)).toBe(true)
    expect(countActiveRequestFilters(active)).toBe(5)

    // Issue #2118: the source counts as a filter once it narrows the rows to the gateway's or a worker's.
    expect(countActiveRequestFilters({ ...emptyRequestLogsFilter, source: "worker" })).toBe(1)
  })

  it("derives sorted unique filter options from usage summary and rows", () => {
    const emptyCounts = {
      requests: 1,
      failed: 0,
      prompt_tokens: 0,
      measured_prompt_tokens: 0,
      estimated_requests: 0,
      estimated_prompt_tokens: 0,
      cached_tokens: 0,
      completion_tokens: 0,
      reasoning_tokens: 0,
      cost_micros: 0,
      unpriced: 0,
      web_searches: 0,
      audio_seconds: 0,
      characters: 0,
      images: 0,
    }
    const usage: GatewayUsage = {
      since: "2026-12-04T03:00:00Z",
      until: "2026-12-05T03:00:00Z",
      bucket_seconds: 3600,
      ledger: false,
      totals: emptyCounts,
      buckets: [],
      by_model: [
        { id: "sol", name: "sol", counts: emptyCounts },
        { id: "gpt-5", name: "gpt-5", counts: emptyCounts },
      ],
      by_key: [
        { id: "gwk_1", name: "pi", counts: emptyCounts },
        { id: "workers", name: "Workers", counts: emptyCounts },
      ],
      by_account: [{ id: "acc_1", name: "Claude Pro", counts: emptyCounts }],
      by_provider: [
        {
          provider: "claude-subscription",
          model: "claude-sonnet-5-5",
          requests: 1,
          ok: 1,
          failed: 0,
          client_gone: 0,
          no_account: 0,
          cost_micros: 0,
          exact: true,
        },
      ],
      speed_by_account: [],
    }

    const rows = [
      makeRequest({
        provider: "openrouter",
        model: "claude-3.5",
        key_id: "gwk_2",
        key_name: "cli",
        account_id: "acc_2",
        account_label: "Work",
      }),
    ]

    const opts = deriveRequestFilterOptions(usage, rows)
    expect(opts.providers.map((o) => o.value)).toEqual(["claude-subscription", "openrouter"])
    expect(opts.models.map((o) => o.value)).toEqual(["claude-3.5", "gpt-5", "sol"])
    // Aggregate "workers" group is excluded because it is not a real gateway key_id
    expect(opts.keys).toEqual([
      { value: "gwk_2", label: "cli" },
      { value: "gwk_1", label: "pi" },
    ])
    expect(opts.accounts).toEqual([
      { value: "acc_1", label: "Claude Pro" },
      { value: "acc_2", label: "Work" },
    ])
  })
})

describe("getResilienceBadges", () => {
  it("returns no badges for a clean single-attempt success", () => {
    expect(getResilienceBadges(makeRequest())).toEqual([])
  })

  it("badges account rotation recovery with attempt count and cooling details", () => {
    const badges = getResilienceBadges(
      makeRequest({
        attempts: 3,
        outcome: "ok",
        account_id: "acc_2",
        cooling_code: "rate_limit",
        moved_on_reason: "acc_1: 429 too many requests",
      }),
    )

    expect(badges.map((b) => b.label)).toEqual(["Rotated", "3 attempts"])
    expect(badges[0]?.tone).toBe("warning")
    expect(badges[0]?.title).toContain("Rate limit")
    expect(badges[0]?.title).toContain("acc_1: 429 too many requests")
  })

  it("badges provider fallback recovery when no subscription account served", () => {
    const badges = getResilienceBadges(
      makeRequest({
        attempts: 2,
        outcome: "ok",
        account_id: undefined,
        cooling_code: "overloaded",
      }),
    )

    expect(badges.map((b) => b.label)).toEqual(["Fallback", "2 attempts"])
    expect(badges[0]?.title).toContain("Overloaded")
  })

  it("badges attempts on failed multi-attempt requests without a recovery label", () => {
    const badges = getResilienceBadges(
      makeRequest({
        attempts: 2,
        outcome: "upstream_error",
        refusal: "policy_refusal",
      }),
    )

    expect(badges.map((b) => b.label)).toEqual(["2 attempts", "Policy refusal"])
    expect(badges[1]?.tone).toBe("destructive")
  })

  it("maps cooling codes to readable labels", () => {
    expect(coolingCodeLabel("usage_limit")).toBe("Usage limit")
    expect(coolingCodeLabel("rate_limit")).toBe("Rate limit")
    expect(coolingCodeLabel("billing")).toBe("Billing")
    expect(coolingCodeLabel("auth")).toBe("Auth error")
    expect(coolingCodeLabel("overloaded")).toBe("Overloaded")
    expect(coolingCodeLabel("unknown")).toBe("Cooldown")
  })
})

describe("buildRequestCopyText", () => {
  it("includes request metadata, resilience details, and error text", () => {
    const text = buildRequestCopyText(
      makeRequest({
        outcome: "upstream_error",
        status: 429,
        attempts: 2,
        account_id: "acc_1",
        account_label: "Claude Max",
        cooling_code: "rate_limit",
        moved_on_reason: "primary timed out",
        ttft_ms: 420,
        tokens_per_second: 52.5,
        cost_micros: 12_300,
        error: "rate limit exceeded",
      }),
    )

    expect(text).toContain("Request ID: gwu_1")
    expect(text).toContain("Outcome: Refused (upstream_error)")
    expect(text).toContain("Account: Claude Max")
    expect(text).toContain("Targets tried: 2, the last served")
    expect(text).toContain("Cooling reason: Rate limit (rate_limit)")
    expect(text).toContain("Moved on: primary timed out")
    expect(text).toContain("First token: 420 ms")
    expect(text).toContain("Speed: 52.5 tok/s")
    expect(text).toContain("API cost: $0.0123 as claude-sonnet-5-5")
    expect(text).toContain("Error:\nrate limit exceeded")
    expect(text).toContain("Source: Gateway (gateway)")
  })

  it("says a native agy worker's turn came from the worker (issue #2118)", () => {
    const text = buildRequestCopyText(makeRequest({ source: "worker" }))

    expect(text).toContain("Source: Worker (worker)")
  })
})

describe("polling guard and snapshot signature", () => {
  it("enables auto-refresh only when opted in, tab visible, and on page 1", () => {
    expect(shouldAutoRefresh(true, true, 0)).toBe(true)
    expect(shouldAutoRefresh(false, true, 0)).toBe(false)
    expect(shouldAutoRefresh(true, false, 0)).toBe(false)
    expect(shouldAutoRefresh(true, true, 50)).toBe(false)
  })

  it("resolves initial visibility safely", () => {
    expect(typeof resolveInitialVisibility()).toBe("boolean")
  })

  it("computes stable signatures and detects changes", () => {
    const a = [makeRequest({ id: "gwu_1", duration_ms: 1000 })]
    const same = [makeRequest({ id: "gwu_1", duration_ms: 1000 })]
    const changed = [makeRequest({ id: "gwu_1", duration_ms: 1200 })]

    expect(computeRequestsSignature(undefined)).toBe("")
    expect(computeRequestsSignature([])).toBe("")
    expect(computeRequestsSignature(a)).toBe(computeRequestsSignature(same))
    expect(computeRequestsSignature(a)).not.toBe(computeRequestsSignature(changed))
  })
})
