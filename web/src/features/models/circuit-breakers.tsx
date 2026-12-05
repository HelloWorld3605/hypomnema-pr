import { CheckCircle2, RotateCcw, ShieldAlert } from "lucide-react"
import { useEffect, useState } from "react"

import type { GatewayBreaker } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { SettingsSection } from "@/components/settings-page"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { said } from "@/lib/said"

import {
  breakerKey,
  breakerStateBadge,
  formatCountdown,
  hasActiveCountdown,
  remainingSeconds,
} from "./circuit-breakers-state"
import { useGatewayBreakers, useResetGatewayBreakers } from "./use-models"

// CircuitBreakers shows tripped per-model circuit breakers in the model gateway with live cooldown
// countdowns, failure counts, last error, per-pair Reset, and Reset All with confirmation
// (learned from 9router-go's ModelBreakerView.svelte).
export function CircuitBreakers() {
  const query = useGatewayBreakers()
  const reset = useResetGatewayBreakers()
  const breakers = query.data ?? []

  const [nowMs, setNowMs] = useState(() => Date.now())
  const [confirmResetAll, setConfirmResetAll] = useState(false)
  const [pendingKey, setPendingKey] = useState<string | null>(null)

  const ticking = hasActiveCountdown(breakers, nowMs)
  useEffect(() => {
    if (!ticking) return
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [ticking])

  function handleResetOne(breaker: GatewayBreaker) {
    const key = breakerKey(breaker.provider, breaker.model)
    setPendingKey(key)
    reset.mutate(
      { provider: breaker.provider, model: breaker.model },
      {
        onSuccess: () => said(`Reset circuit breaker for ${breaker.provider}/${breaker.model}`),
        onSettled: () => setPendingKey(null),
      },
    )
  }

  function handleResetAll() {
    setConfirmResetAll(false)
    setPendingKey("*")
    reset.mutate(
      {},
      {
        onSuccess: (answer) => {
          const count = answer.reset_count
          said(
            count === 1 ? "Reset 1 model circuit breaker" : `Reset ${count} model circuit breakers`,
          )
        },
        onSettled: () => setPendingKey(null),
      },
    )
  }

  return (
    <SettingsSection
      id="circuit-breakers"
      icon={ShieldAlert}
      title="Circuit breakers"
      note="Models temporarily short-circuited after repeated upstream failures. They probe automatically when the cooldown ends, or you can reset them immediately."
    >
      {query.isPending ? (
        <p className="text-sm text-muted-foreground">Checking circuit breakers…</p>
      ) : breakers.length === 0 ? (
        <div
          data-testid="breakers-healthy"
          className="flex items-center gap-3 rounded-xl border bg-card px-4 py-3"
        >
          <CheckCircle2 className="size-4 shrink-0 text-done" aria-hidden />
          <div className="min-w-0">
            <p className="text-sm font-medium text-foreground">All models healthy</p>
            <p className="text-xs text-muted-foreground">
              No model circuit breakers are currently tripped.
            </p>
          </div>
        </div>
      ) : (
        <div className="overflow-hidden rounded-xl border bg-card">
          <div className="flex items-center justify-between gap-3 border-b border-border/60 bg-muted/30 px-4 py-2.5">
            <div className="flex items-center gap-2">
              <Badge variant="destructive">{breakers.length} tripped</Badge>
              <span className="text-xs text-muted-foreground">
                Fast-skipped by the gateway until recovery or reset
              </span>
            </div>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={reset.isPending}
              onClick={() => setConfirmResetAll(true)}
            >
              <RotateCcw className="size-3.5" aria-hidden />
              Reset all
            </Button>
          </div>

          <ul className="divide-y">
            {breakers.map((breaker) => {
              const key = breakerKey(breaker.provider, breaker.model)
              const secs = remainingSeconds(breaker, nowMs)
              const badge = breakerStateBadge(breaker, nowMs)
              const resettingThis = reset.isPending && (pendingKey === key || pendingKey === "*")

              return (
                <li
                  key={key}
                  data-testid="breaker-row"
                  className="flex items-center justify-between gap-4 px-4 py-3"
                >
                  <div className="min-w-0 flex-1 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="truncate font-mono text-xs font-medium text-foreground">
                        {breaker.provider} / {breaker.model}
                      </span>
                      <Badge variant={badge.tone}>{badge.label}</Badge>
                    </div>
                    <p className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
                      <span className="font-medium text-foreground/80 tabular-nums">
                        {formatCountdown(secs)}
                      </span>
                      <span aria-hidden>·</span>
                      <span>
                        {breaker.failures} {breaker.failures === 1 ? "failure" : "failures"}
                      </span>
                      {breaker.cycles > 1 && (
                        <>
                          <span aria-hidden>·</span>
                          <span>cycle {breaker.cycles}</span>
                        </>
                      )}
                    </p>
                    {breaker.last_error && (
                      <p
                        className="truncate text-xs text-muted-foreground"
                        title={breaker.last_error}
                      >
                        {breaker.last_error}
                      </p>
                    )}
                  </div>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={reset.isPending}
                    onClick={() => handleResetOne(breaker)}
                    aria-label={`Reset ${breaker.provider}/${breaker.model}`}
                  >
                    {resettingThis ? "Resetting…" : "Reset"}
                  </Button>
                </li>
              )
            })}
          </ul>
        </div>
      )}

      <ErrorAlert error={query.error ?? reset.error} />

      <AlertDialog open={confirmResetAll} onOpenChange={setConfirmResetAll}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Reset all circuit breakers?</AlertDialogTitle>
            <AlertDialogDescription>
              This immediately clears {breakers.length} tripped{" "}
              {breakers.length === 1 ? "model" : "models"} so the gateway will try them again on the
              next request.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={handleResetAll}>Reset all</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </SettingsSection>
  )
}
