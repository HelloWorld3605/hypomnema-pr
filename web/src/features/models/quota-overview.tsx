import { Meter as BaseMeter } from "@base-ui/react/meter"
import { Link } from "@tanstack/react-router"
import { ChevronRight, Gauge, Pause, Play, Timer } from "lucide-react"
import { useMemo, useState } from "react"

import { disableAccount, enableAccount } from "@/api/generated/sdk.gen"
import type { AccountLimits } from "@/api/generated/types.gen"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { ProviderMark } from "@/components/icons/model-mark"
import { SettingsSection } from "@/components/settings-page"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useNow } from "@/hooks/use-now"
import { usePrivacyMask } from "@/hooks/use-privacy"
import { dimmed, toneColors } from "@/lib/meter-tone"
import { formatAccountLabel } from "@/lib/privacy"
import { cn } from "@/lib/utils"

import { limitsWhy, type Subscription, until } from "./models-state"
import {
  buildQuotaItems,
  bulkActionTargets,
  formatResetCountdown,
  quotaHealthSummary,
  quotaStatusBadge,
  sortQuotaItems,
  type QuotaHealthItem,
  type QuotaSortMode,
} from "./quota-overview-state"
import { useAllAccountLimits, useRefreshAccounts } from "./use-models"

// QuotaHealthOverview gives one glanceable view of remaining quota across every subscription account, learned from
// OmniRoute's QuotaHealthOverview.tsx and 9router-go's QuotaTrackerView.svelte: remaining % capsule, reset countdown,
// status badge, Expiring / Lowest vs Provider order sort, and confirmed bulk Pause depleted / Resume available.
export function QuotaHealthOverview({ subscriptions }: { subscriptions: Subscription[] }) {
  const [sortMode, setSortMode] = useState<QuotaSortMode>("expiring")
  const { masked } = usePrivacyMask()
  const refreshAccounts = useRefreshAccounts()
  const now = useNow(true, 60_000)

  const allAccounts = useMemo(
    () => subscriptions.flatMap((subscription) => subscription.accounts),
    [subscriptions],
  )
  const limitQueries = useAllAccountLimits(allAccounts)

  const items = useMemo(() => {
    const limitsMap = new Map<string, AccountLimits | undefined>()
    const loadingMap = new Map<string, boolean>()

    allAccounts.forEach((account, index) => {
      const query = limitQueries[index]
      limitsMap.set(account.id, query?.data)
      loadingMap.set(account.id, Boolean(query?.isPending && account.sign_in === "active"))
    })

    return buildQuotaItems(subscriptions, limitsMap, loadingMap, now)
  }, [allAccounts, limitQueries, now, subscriptions])

  if (items.length === 0) return null

  const sorted = sortQuotaItems(items, sortMode)
  const summary = quotaHealthSummary(items)
  const { pauseDepleted, resumeAvailable } = bulkActionTargets(items, now)

  return (
    <SettingsSection
      id="quota-health"
      icon={Gauge}
      title="Quota health"
      note="Remaining quota across all subscription accounts. Sort by lowest remaining or provider order, or pause depleted accounts in bulk."
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div
          className="flex flex-wrap items-center gap-2 text-xs text-muted-foreground"
          data-testid="quota-health-summary"
        >
          <span>{summary.healthy} healthy</span>
          {summary.low > 0 && <span>· {summary.low} low</span>}
          {summary.depleted > 0 && (
            <span className="text-destructive">· {summary.depleted} depleted</span>
          )}
          {summary.paused > 0 && <span>· {summary.paused} paused</span>}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <ToggleGroup
            aria-label="Sort quota overview"
            value={[sortMode]}
            onValueChange={(next: string[]) => next[0] && setSortMode(next[0] as QuotaSortMode)}
            variant="choice"
            size="sm"
            spacing={1}
          >
            <ToggleGroupItem value="expiring">Expiring / lowest</ToggleGroupItem>
            <ToggleGroupItem value="provider">Provider order</ToggleGroupItem>
          </ToggleGroup>

          <ConfirmDialog
            trigger={
              <Button variant="outline" size="sm" disabled={pauseDepleted.length === 0}>
                <Pause data-icon="inline-start" />
                Pause depleted{pauseDepleted.length > 0 ? ` (${pauseDepleted.length})` : ""}
              </Button>
            }
            title={`Pause ${pauseDepleted.length} depleted ${pauseDepleted.length === 1 ? "account" : "accounts"}?`}
            consequence="These accounts have 0% quota left and will be taken out of use until you resume them."
            action="Pause depleted"
            run={async () => {
              await Promise.all(
                pauseDepleted.map((item) =>
                  disableAccount({ path: { account_id: item.account.id }, throwOnError: true }),
                ),
              )
            }}
            onDone={refreshAccounts}
            done={`Paused ${pauseDepleted.length} depleted ${pauseDepleted.length === 1 ? "account" : "accounts"}`}
          />

          <ConfirmDialog
            trigger={
              <Button variant="outline" size="sm" disabled={resumeAvailable.length === 0}>
                <Play data-icon="inline-start" />
                Resume available{resumeAvailable.length > 0 ? ` (${resumeAvailable.length})` : ""}
              </Button>
            }
            variant="default"
            title={`Resume ${resumeAvailable.length} available ${resumeAvailable.length === 1 ? "account" : "accounts"}?`}
            consequence="These paused accounts have quota available again and will be put back in use by the gateway."
            action="Resume available"
            run={async () => {
              await Promise.all(
                resumeAvailable.map((item) =>
                  enableAccount({ path: { account_id: item.account.id }, throwOnError: true }),
                ),
              )
            }}
            onDone={refreshAccounts}
            done={`Resumed ${resumeAvailable.length} available ${resumeAvailable.length === 1 ? "account" : "accounts"}`}
          />
        </div>
      </div>

      <ul
        className="flex flex-col divide-y overflow-hidden rounded-xl border bg-card"
        data-testid="quota-health-list"
      >
        {sorted.map((item) => (
          <QuotaHealthRow key={item.account.id} item={item} masked={masked} now={now} />
        ))}
      </ul>
    </SettingsSection>
  )
}

function QuotaHealthRow({
  item,
  masked,
  now,
}: {
  item: QuotaHealthItem
  masked: boolean
  now: number
}) {
  const badge = quotaStatusBadge(item.status)
  const displayLabel = formatAccountLabel(item.account.label, masked)
  const displayEmail =
    item.account.email && item.account.email !== item.account.label
      ? formatAccountLabel(item.account.email, masked)
      : undefined
  const countdown = formatResetCountdown(item.earliestResetAt, now)
  const resetTitle = item.earliestResetAt ? `Resets ${until(item.earliestResetAt, now)}` : undefined
  const unavailableWhy = item.limits ? limitsWhy(item.limits, now) : null

  return (
    <li
      data-testid="quota-health-row"
      data-account-id={item.account.id}
      data-status={item.status}
      className={cn(
        "flex flex-col gap-2.5 px-4 py-3 sm:flex-row sm:items-center sm:gap-4",
        item.status === "paused" && "opacity-75",
      )}
    >
      <div className="flex min-w-0 flex-1 items-center gap-2.5">
        <ProviderMark kind={item.provider.kind} className="size-5 shrink-0" />
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
            <span className="truncate text-sm font-medium text-foreground">{displayLabel}</span>
            <span className="text-xs text-muted-foreground">{item.providerName}</span>
          </div>
          {displayEmail && <p className="truncate text-xs text-muted-foreground">{displayEmail}</p>}
        </div>
      </div>

      <div className="flex flex-1 flex-col gap-1 sm:max-w-xs">
        {item.loading ? (
          <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
            <Spinner />
            Loading limits…
          </span>
        ) : item.remainingPercent !== null ? (
          <RemainingCapsule
            label={`Remaining quota for ${displayLabel}`}
            remaining={item.remainingPercent}
            status={item.status}
            windowName={item.limitingWindow?.name}
          />
        ) : (
          <span className="text-xs text-muted-foreground">
            {unavailableWhy ?? "No quota meter"}
          </span>
        )}
        {countdown && (
          <span
            className="inline-flex items-center gap-1 text-xs text-muted-foreground tabular-nums"
            title={resetTitle}
          >
            <Timer className="size-3 shrink-0" aria-hidden />
            Resets {countdown}
          </span>
        )}
      </div>

      <div className="flex items-center justify-between gap-2 sm:justify-end">
        <Badge variant={badge.tone}>{badge.label}</Badge>
        <Link
          to="/settings/models/$provider"
          params={{ provider: item.provider.name }}
          aria-label={`Open ${item.providerName} details`}
          className="inline-flex items-center gap-0.5 rounded-md px-1.5 py-1 text-xs text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
        >
          Details
          <ChevronRight className="size-3.5" aria-hidden />
        </Link>
      </div>
    </li>
  )
}

function RemainingCapsule({
  label,
  remaining,
  status,
  windowName,
}: {
  label: string
  remaining: number
  status: QuotaHealthItem["status"]
  windowName?: string
}) {
  const fillClass =
    status === "paused"
      ? dimmed
      : status === "depleted"
        ? toneColors.crit
        : status === "low"
          ? toneColors.warn
          : toneColors.good

  return (
    <BaseMeter.Root
      value={remaining}
      min={0}
      max={100}
      aria-label={label}
      className="flex w-full min-w-0 items-center gap-2 text-xs tabular-nums"
    >
      <span className="min-w-14 shrink-0 font-medium text-foreground">{remaining}% left</span>
      <BaseMeter.Track className="block h-2 min-w-12 flex-1 overflow-hidden rounded-full bg-muted">
        <BaseMeter.Indicator className={cn("block h-full rounded-full", fillClass)} />
      </BaseMeter.Track>
      {windowName && (
        <span className="hidden max-w-20 truncate text-muted-foreground md:inline">
          {windowName}
        </span>
      )}
    </BaseMeter.Root>
  )
}
