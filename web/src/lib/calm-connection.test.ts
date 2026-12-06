import { act, renderHook } from "@testing-library/react"
import { afterEach, describe, expect, test, vi } from "vitest"

import {
  CALM_STATUS_IDLE,
  CALM_STATUS_SCHEDULE,
  type ConnectionState,
  stepCalmConnectionState,
  useCalmConnectionState,
} from "./calm-connection"

afterEach(() => {
  vi.useRealTimers()
})

describe("stepCalmConnectionState", () => {
  test("hides brief reconnect drops after a known-good connection until grace window expires", () => {
    const dropped = stepCalmConnectionState(CALM_STATUS_IDLE, {
      state: "reconnecting",
      lastConnectedAt: 1_000,
      now: 10_000,
    })
    expect(dropped.presented).toBe("connected")
    expect(dropped.recheckInMs).toBe(CALM_STATUS_SCHEDULE.revealDelayMs)

    // Still hidden at 2s (typical quick drop / tab wakeup).
    const at2s = stepCalmConnectionState(dropped.next, {
      state: "reconnecting",
      lastConnectedAt: 1_000,
      now: 12_000,
    })
    expect(at2s.presented).toBe("connected")
    expect(at2s.recheckInMs).toBe(CALM_STATUS_SCHEDULE.revealDelayMs - 2_000)

    // Revealed once the grace window elapses.
    const atGrace = stepCalmConnectionState(at2s.next, {
      state: "reconnecting",
      lastConnectedAt: 1_000,
      now: 10_000 + CALM_STATUS_SCHEDULE.revealDelayMs,
    })
    expect(atGrace.presented).toBe("reconnecting")
    expect(atGrace.recheckInMs).toBeNull()
  })

  test("holds a revealed banner for minVisibleMs before hiding on recovery", () => {
    const dropped = stepCalmConnectionState(CALM_STATUS_IDLE, {
      state: "reconnecting",
      lastConnectedAt: 1_000,
      now: 10_000,
    })
    const shownAt = 10_000 + CALM_STATUS_SCHEDULE.revealDelayMs
    const shown = stepCalmConnectionState(dropped.next, {
      state: "reconnecting",
      lastConnectedAt: 1_000,
      now: shownAt,
    })
    expect(shown.presented).toBe("reconnecting")

    // Immediately reconnects: stays visible briefly to avoid a flash.
    const recovering = stepCalmConnectionState(shown.next, {
      state: "connected",
      lastConnectedAt: shownAt + 100,
      now: shownAt + 100,
      shown: "reconnecting",
    })
    expect(recovering.presented).toBe("reconnecting")
    expect(recovering.recheckInMs).toBe(CALM_STATUS_SCHEDULE.minVisibleMs - 100)

    // After minVisibleMs elapses, clears cleanly back to connected.
    const cleared = stepCalmConnectionState(recovering.next, {
      state: "connected",
      lastConnectedAt: shownAt + 100,
      now: shownAt + CALM_STATUS_SCHEDULE.minVisibleMs,
      shown: "reconnecting",
    })
    expect(cleared.presented).toBe("connected")
    expect(cleared.recheckInMs).toBeNull()
  })

  test("surfaces offline, auth-failed, and initial connect failures immediately", () => {
    const offline = stepCalmConnectionState(CALM_STATUS_IDLE, {
      state: "offline",
      lastConnectedAt: 1_000,
      now: 10_000,
    })
    expect(offline.presented).toBe("offline")
    expect(offline.recheckInMs).toBeNull()

    const authFailed = stepCalmConnectionState(CALM_STATUS_IDLE, {
      state: "auth-failed",
      lastConnectedAt: 1_000,
      now: 10_000,
    })
    expect(authFailed.presented).toBe("auth-failed")
    expect(authFailed.recheckInMs).toBeNull()

    const initialFail = stepCalmConnectionState(CALM_STATUS_IDLE, {
      state: "reconnecting",
      lastConnectedAt: null,
      now: 10_000,
    })
    expect(initialFail.presented).toBe("reconnecting")
    expect(initialFail.recheckInMs).toBeNull()
  })
})

describe("useCalmConnectionState", () => {
  test("reveals reconnecting only after the grace window and clears after recovery", () => {
    vi.useFakeTimers()
    vi.setSystemTime(10_000)

    const { result, rerender } = renderHook(
      ({ state, lastConnectedAt }: { state: ConnectionState; lastConnectedAt: number | null }) =>
        useCalmConnectionState(state, lastConnectedAt),
      { initialProps: { state: "connected" as ConnectionState, lastConnectedAt: 10_000 } },
    )
    expect(result.current).toBe("connected")

    rerender({ state: "reconnecting", lastConnectedAt: 10_000 })
    expect(result.current).toBe("connected")

    act(() => {
      vi.advanceTimersByTime(CALM_STATUS_SCHEDULE.revealDelayMs - 1)
    })
    expect(result.current).toBe("connected")

    act(() => {
      vi.advanceTimersByTime(1)
    })
    expect(result.current).toBe("reconnecting")

    rerender({ state: "connected", lastConnectedAt: Date.now() })
    act(() => {
      vi.advanceTimersByTime(CALM_STATUS_SCHEDULE.minVisibleMs)
    })
    expect(result.current).toBe("connected")
  })
})
