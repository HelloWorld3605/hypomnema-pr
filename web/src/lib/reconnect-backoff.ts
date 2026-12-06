// Bounded exponential reconnect backoff with jitter and navigator.onLine awareness (issue #2210).
// From: OpenClaw ui/src/api/gateway-browser-socket.ts:51-90, gateway-heartbeat-policy.ts:6-17,
// and app/gateway-page-activation.ts:57-102.

export type ReconnectBackoffOptions = {
  baseMs?: number
  maxMs?: number
  jitter?: number
  random?: () => number
}

const DEFAULT_BASE_MS = 1_000
const DEFAULT_MAX_MS = 15_000
const DEFAULT_JITTER = 0.2

export type ReconnectBackoff = {
  nextDelayMs: () => number
  reset: () => void
  attempts: () => number
}

// createReconnectBackoff yields 1s -> 2s -> 4s -> 8s -> 15s (capped) with +/-20% jitter,
// resetting on the first successful frame or open.
export function createReconnectBackoff(options: ReconnectBackoffOptions = {}): ReconnectBackoff {
  const baseMs = options.baseMs ?? DEFAULT_BASE_MS
  const maxMs = options.maxMs ?? DEFAULT_MAX_MS
  const jitter = options.jitter ?? DEFAULT_JITTER
  const random = options.random ?? Math.random
  let attempt = 0

  return {
    nextDelayMs() {
      const raw = Math.min(baseMs * 2 ** attempt, maxMs)
      attempt += 1
      const factor = 1 + (random() * 2 - 1) * jitter
      return Math.max(0, Math.round(raw * factor))
    },
    reset() {
      attempt = 0
    },
    attempts() {
      return attempt
    },
  }
}

export function isBrowserOnline(): boolean {
  return typeof navigator === "undefined" || navigator.onLine !== false
}

// waitForReconnect pauses until either the backoff delay elapses, the browser comes back online,
// or signal aborts. While navigator.onLine is false, it waits indefinitely for the window "online"
// event so offline tabs do not spin reconnect timers.
export function waitForReconnect(delayMs: number, signal: AbortSignal): Promise<boolean> {
  if (signal.aborted) return Promise.resolve(false)

  return new Promise((resolve) => {
    let timer: ReturnType<typeof setTimeout> | undefined

    const finish = (proceed: boolean) => {
      if (timer !== undefined) clearTimeout(timer)
      signal.removeEventListener("abort", onAbort)
      if (typeof window !== "undefined") window.removeEventListener("online", onOnline)
      resolve(proceed)
    }

    const onAbort = () => finish(false)
    const onOnline = () => finish(true)

    signal.addEventListener("abort", onAbort, { once: true })
    if (typeof window !== "undefined") window.addEventListener("online", onOnline, { once: true })

    if (isBrowserOnline()) {
      timer = setTimeout(() => finish(true), delayMs)
    }
  })
}

// isAuthFailure detects a 401 response from the generated SSE client ("SSE failed: 401 ...") or
// a structured error object carrying status 401.
export function isAuthFailure(error: unknown): boolean {
  if (error instanceof Error && /\b401\b/.test(error.message)) return true
  if (typeof error === "object" && error !== null && "status" in error) {
    return (error as { status?: unknown }).status === 401
  }
  return false
}
