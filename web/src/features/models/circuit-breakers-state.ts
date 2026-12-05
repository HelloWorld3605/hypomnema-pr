import type { GatewayBreaker } from "@/api/generated/types.gen"

import type { Tone } from "./models-state"

// Pure formatting and countdown helpers for the per-model circuit breakers panel
// (learned from 9router-go's ModelBreakerView.svelte).

export function breakerKey(provider: string, model: string): string {
  return `${provider}/${model}`
}

export function remainingSeconds(breaker: GatewayBreaker, nowMs: number): number {
  if (breaker.cooldown_until) {
    const targetMs = new Date(breaker.cooldown_until).getTime()
    if (Number.isFinite(targetMs)) {
      return Math.max(0, Math.ceil((targetMs - nowMs) / 1000))
    }
  }
  return Math.max(0, breaker.retry_after_seconds)
}

export function formatCountdown(seconds: number): string {
  if (seconds <= 0) return "Ready to probe"
  if (seconds < 60) return `${seconds}s`

  const hours = Math.floor(seconds / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  const secs = seconds % 60

  if (hours > 0) {
    return minutes > 0 ? `${hours}h ${minutes}m` : `${hours}h`
  }
  return secs > 0 ? `${minutes}m ${secs}s` : `${minutes}m`
}

export function breakerStateBadge(
  breaker: GatewayBreaker,
  nowMs: number,
): { label: string; tone: Tone } {
  if (breaker.state === "open" && remainingSeconds(breaker, nowMs) > 0) {
    return { label: "Open", tone: "destructive" }
  }
  return { label: "Half-open", tone: "warning" }
}

export function hasActiveCountdown(breakers: GatewayBreaker[], nowMs: number): boolean {
  return breakers.some((b) => {
    if (!b.cooldown_until) return false
    const targetMs = new Date(b.cooldown_until).getTime()
    return Number.isFinite(targetMs) && targetMs > nowMs
  })
}
