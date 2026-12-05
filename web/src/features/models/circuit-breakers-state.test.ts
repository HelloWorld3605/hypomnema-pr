import { describe, expect, it } from "vitest"

import type { GatewayBreaker } from "@/api/generated/types.gen"

import {
  breakerKey,
  breakerStateBadge,
  formatCountdown,
  hasActiveCountdown,
  remainingSeconds,
} from "./circuit-breakers-state"

const now = new Date("2026-12-05T03:00:00Z").getTime()

const breaker = (more: Partial<GatewayBreaker> = {}): GatewayBreaker => ({
  provider: "anthropic",
  model: "claude-opus-4",
  state: "open",
  failures: 5,
  cycles: 1,
  retry_after_seconds: 30,
  cooldown_until: "2026-12-05T03:00:30Z",
  ...more,
})

describe("circuit-breakers-state", () => {
  it("builds a stable provider/model key", () => {
    expect(breakerKey("openrouter", "openai/gpt-5")).toBe("openrouter/openai/gpt-5")
  })

  it("computes remaining seconds from cooldown_until when present", () => {
    expect(remainingSeconds(breaker(), now)).toBe(30)
    expect(remainingSeconds(breaker(), now + 10_500)).toBe(20)
    expect(remainingSeconds(breaker(), now + 35_000)).toBe(0)
  })

  it("falls back to retry_after_seconds when cooldown_until is absent", () => {
    expect(
      remainingSeconds(breaker({ cooldown_until: undefined, retry_after_seconds: 12 }), now),
    ).toBe(12)
  })

  it("formats countdowns cleanly", () => {
    expect(formatCountdown(0)).toBe("Ready to probe")
    expect(formatCountdown(-5)).toBe("Ready to probe")
    expect(formatCountdown(42)).toBe("42s")
    expect(formatCountdown(60)).toBe("1m")
    expect(formatCountdown(95)).toBe("1m 35s")
    expect(formatCountdown(3600)).toBe("1h")
    expect(formatCountdown(3720)).toBe("1h 2m")
  })

  it("computes state badge and transitions expired open breakers to Half-open", () => {
    expect(breakerStateBadge(breaker(), now)).toEqual({ label: "Open", tone: "destructive" })
    expect(breakerStateBadge(breaker(), now + 30_000)).toEqual({
      label: "Half-open",
      tone: "warning",
    })
    expect(
      breakerStateBadge(breaker({ state: "half_open", cooldown_until: undefined }), now),
    ).toEqual({
      label: "Half-open",
      tone: "warning",
    })
  })

  it("detects whether any breaker has an active future countdown", () => {
    expect(hasActiveCountdown([], now)).toBe(false)
    expect(hasActiveCountdown([breaker()], now)).toBe(true)
    expect(hasActiveCountdown([breaker()], now + 30_000)).toBe(false)
    expect(hasActiveCountdown([breaker({ cooldown_until: undefined })], now)).toBe(false)
  })
})
