import { useSyncExternalStore } from "react"

import type { ConnectionState } from "./calm-connection"

// Shared live event-stream connection state (issue #2210).
// Updated by useLiveUpdates and read by AppShell's calm connection banner and polling hooks
// that relax their fallback interval while /events/stream is live.

type LiveConnectionSnapshot = {
  state: ConnectionState
  lastConnectedAt: number | null
  live: boolean
}

const initial: LiveConnectionSnapshot = {
  state: "connecting",
  lastConnectedAt: null,
  live: false,
}

let snapshot: LiveConnectionSnapshot = initial
const listeners = new Set<() => void>()

function emit() {
  for (const notify of listeners) notify()
}

export function setLiveConnectionState(next: ConnectionState, now = Date.now()) {
  if (snapshot.state === next) return
  const lastConnectedAt = next === "connected" ? now : snapshot.lastConnectedAt
  snapshot = { state: next, lastConnectedAt, live: next === "connected" }
  emit()
}

export function resetLiveConnection() {
  snapshot = initial
  emit()
}

function subscribe(notify: () => void) {
  listeners.add(notify)
  return () => listeners.delete(notify)
}

export function useLiveConnection(): LiveConnectionSnapshot {
  return useSyncExternalStore(
    subscribe,
    () => snapshot,
    () => initial,
  )
}
