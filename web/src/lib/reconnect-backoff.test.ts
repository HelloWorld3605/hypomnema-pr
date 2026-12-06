import { afterEach, describe, expect, test, vi } from "vitest"

import { createReconnectBackoff, isAuthFailure, waitForReconnect } from "./reconnect-backoff"

const originalOnLine = Object.getOwnPropertyDescriptor(Navigator.prototype, "onLine")

function setOnline(online: boolean) {
  Object.defineProperty(navigator, "onLine", {
    configurable: true,
    get: () => online,
  })
}

afterEach(() => {
  vi.useRealTimers()
  if (originalOnLine) {
    Object.defineProperty(Navigator.prototype, "onLine", originalOnLine)
  }
})

describe("createReconnectBackoff", () => {
  test("grows exponentially from 1s to 15s cap and resets on success", () => {
    const backoff = createReconnectBackoff({ random: () => 0.5 })

    expect(backoff.nextDelayMs()).toBe(1_000)
    expect(backoff.nextDelayMs()).toBe(2_000)
    expect(backoff.nextDelayMs()).toBe(4_000)
    expect(backoff.nextDelayMs()).toBe(8_000)
    expect(backoff.nextDelayMs()).toBe(15_000)
    expect(backoff.nextDelayMs()).toBe(15_000)
    expect(backoff.attempts()).toBe(6)

    backoff.reset()
    expect(backoff.attempts()).toBe(0)
    expect(backoff.nextDelayMs()).toBe(1_000)
  })

  test("applies +/-20% jitter around the base delay", () => {
    const low = createReconnectBackoff({ random: () => 0 })
    const high = createReconnectBackoff({ random: () => 1 })

    expect(low.nextDelayMs()).toBe(800)
    expect(high.nextDelayMs()).toBe(1_200)
  })
})

describe("waitForReconnect", () => {
  test("resolves true after delay when browser is online", async () => {
    vi.useFakeTimers()
    setOnline(true)
    const controller = new AbortController()

    const waiting = waitForReconnect(2_000, controller.signal)
    await vi.advanceTimersByTimeAsync(1_999)
    let done = false
    void waiting.then(() => {
      done = true
    })
    await Promise.resolve()
    expect(done).toBe(false)

    await vi.advanceTimersByTimeAsync(1)
    await expect(waiting).resolves.toBe(true)
  })

  test("pauses while offline and resumes immediately on window online event", async () => {
    vi.useFakeTimers()
    setOnline(false)
    const controller = new AbortController()

    let resolved: boolean | undefined
    const waiting = waitForReconnect(1_000, controller.signal).then((v) => {
      resolved = v
      return v
    })

    // Even after 60s offline, it stays paused instead of spinning retries.
    await vi.advanceTimersByTimeAsync(60_000)
    expect(resolved).toBeUndefined()

    setOnline(true)
    window.dispatchEvent(new Event("online"))
    await expect(waiting).resolves.toBe(true)
  })

  test("resolves false immediately when aborted", async () => {
    vi.useFakeTimers()
    setOnline(true)
    const controller = new AbortController()

    const waiting = waitForReconnect(10_000, controller.signal)
    controller.abort()
    await expect(waiting).resolves.toBe(false)
  })
})

describe("isAuthFailure", () => {
  test("detects 401 SSE errors and status objects", () => {
    expect(isAuthFailure(new Error("SSE failed: 401 Unauthorized"))).toBe(true)
    expect(isAuthFailure({ status: 401 })).toBe(true)
    expect(isAuthFailure(new Error("SSE failed: 503 Service Unavailable"))).toBe(false)
    expect(isAuthFailure(new Error("Failed to fetch"))).toBe(false)
    expect(isAuthFailure(null)).toBe(false)
  })
})
