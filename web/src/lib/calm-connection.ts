import { useEffect, useRef, useState } from "react"

// Calm connection state machine (issue #2210).
// Hides brief reconnect drops after a known-good connection for a grace window (~3.5s) while
// surfacing initial connect failures, offline state, and auth failures immediately.
// From: Orca mobile/src/transport/connection/calm-connection-state.ts:9-38 and
// src/shared/remote-runtime/connection-status/calm-status-reveal.ts:4-82.

export type ConnectionState =
  | "connecting"
  | "connected"
  | "reconnecting"
  | "offline"
  | "auth-failed"

export type CalmStatusSchedule = {
  revealDelayMs: number
  minVisibleMs: number
  healthyHoldMs: number
}

export const CALM_STATUS_SCHEDULE: CalmStatusSchedule = {
  revealDelayMs: 3_500,
  minVisibleMs: 1_500,
  healthyHoldMs: 800,
}

export type CalmStatusReveal = {
  downSince: number | null
  shownAt: number | null
  healthySince: number | null
}

export const CALM_STATUS_IDLE: CalmStatusReveal = {
  downSince: null,
  shownAt: null,
  healthySince: null,
}

type CalmStatusStep = {
  next: CalmStatusReveal
  visible: boolean
  recheckInMs: number | null
}

function stepCalmStatusReveal(
  previous: CalmStatusReveal,
  input: {
    down: boolean
    immediate: boolean
    now: number
    since?: number | null
  },
  schedule: CalmStatusSchedule = CALM_STATUS_SCHEDULE,
): CalmStatusStep {
  const { now } = input
  if (input.down) {
    const downSince = previous.downSince ?? Math.min(input.since ?? now, now)
    const shownAt =
      previous.shownAt ??
      (input.immediate || now - downSince >= schedule.revealDelayMs ? now : null)
    return {
      next: { downSince, shownAt, healthySince: null },
      visible: shownAt !== null,
      recheckInMs: shownAt === null ? downSince + schedule.revealDelayMs - now : null,
    }
  }
  if (previous.downSince === null) {
    return { next: CALM_STATUS_IDLE, visible: false, recheckInMs: null }
  }
  const healthySince = previous.healthySince ?? now
  const hideAt = Math.max(
    healthySince + schedule.healthyHoldMs,
    previous.shownAt === null ? 0 : previous.shownAt + schedule.minVisibleMs,
  )
  if (now >= hideAt) {
    return { next: CALM_STATUS_IDLE, visible: false, recheckInMs: null }
  }
  return {
    next: { ...previous, healthySince },
    visible: previous.shownAt !== null,
    recheckInMs: hideAt - now,
  }
}

export function stepCalmConnectionState(
  previous: CalmStatusReveal,
  input: {
    state: ConnectionState
    lastConnectedAt: number | null
    now: number
    since?: number | null
    shown?: ConnectionState
  },
  schedule: CalmStatusSchedule = CALM_STATUS_SCHEDULE,
): { next: CalmStatusReveal; presented: ConnectionState; recheckInMs: number | null } {
  const down =
    input.state === "reconnecting" || input.state === "offline" || input.state === "auth-failed"
  // Hide brief reconnect drops after a known-good connection; surface offline, auth failures,
  // and initial connect failures immediately.
  const healing = input.state === "reconnecting" && input.lastConnectedAt !== null
  const step = stepCalmStatusReveal(
    previous,
    {
      down,
      immediate: down && !healing,
      now: input.now,
      since: input.since,
    },
    schedule,
  )
  return {
    next: step.next,
    presented: !step.visible
      ? input.state === "connecting"
        ? "connecting"
        : "connected"
      : down
        ? input.state
        : (input.shown ?? "connected"),
    recheckInMs: step.recheckInMs,
  }
}

export function useCalmConnectionState(
  state: ConnectionState,
  lastConnectedAt: number | null,
  schedule: CalmStatusSchedule = CALM_STATUS_SCHEDULE,
): ConnectionState {
  const revealRef = useRef<CalmStatusReveal>(CALM_STATUS_IDLE)
  const [presented, setPresented] = useState<ConnectionState>(
    () =>
      stepCalmConnectionState(
        CALM_STATUS_IDLE,
        {
          state,
          lastConnectedAt,
          now: Date.now(),
          since: lastConnectedAt,
        },
        schedule,
      ).presented,
  )
  const [wake, setWake] = useState(0)
  const observedRef = useRef(false)
  const shownRef = useRef(presented)

  useEffect(() => {
    const step = stepCalmConnectionState(
      revealRef.current,
      {
        state,
        lastConnectedAt,
        now: Date.now(),
        since: observedRef.current ? null : lastConnectedAt,
        shown: shownRef.current,
      },
      schedule,
    )
    observedRef.current = true
    revealRef.current = step.next
    shownRef.current = step.presented
    setPresented(step.presented)
    if (step.recheckInMs === null) return

    const timer = setTimeout(() => setWake((count) => count + 1), Math.max(0, step.recheckInMs))
    return () => clearTimeout(timer)
  }, [state, lastConnectedAt, schedule, wake])

  return presented
}
