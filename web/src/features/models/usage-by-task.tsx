import { Link } from "@tanstack/react-router"
import { ChevronLeft, ChevronRight, X } from "lucide-react"

import type { GatewayTaskUsage, GatewayUsage } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { ProviderMark } from "@/components/icons/model-mark"
import { RequestMark } from "@/components/icons/provider-marks"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { usePrivacyMask } from "@/hooks/use-privacy"
import { modelName } from "@/lib/model-name"
import { formatAccountLabel } from "@/lib/privacy"

import {
  duration,
  providerKind,
  runtimeKind,
  runtimeLabel,
  taskActivityLabel,
  taskCost,
  tokens,
  type RequestPeriod,
} from "./usage-state"
import { useGatewayUsageTasks } from "./use-models"

const pageSize = 50
const allFilterValue = "__all__"

const timeFormat = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
})

const shortTimeFormat = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  minute: "2-digit",
})

export interface TaskUsageFilter {
  model: string
  accountId: string
}

// UsageByTask shows one row per Dispatch or Bot chat over the retained period (issue #2168), modeled after Orca's
// recent sessions table (ClaudeUsageDetails.tsx, UsageRecentSessionsTable.tsx): newest last-active first, with the
// same period, model, and account filters and pagination as the Requests list.
export function UsageByTask({
  period,
  usage,
  filter,
  onFilterChange,
  offset,
  onOffsetChange,
}: {
  period: RequestPeriod
  usage: GatewayUsage
  filter: TaskUsageFilter
  onFilterChange: (next: TaskUsageFilter) => void
  offset: number
  onOffsetChange: (next: number) => void
}) {
  const { masked } = usePrivacyMask()
  const { model, accountId } = filter

  const tasks = useGatewayUsageTasks(period, { model, accountId }, offset, pageSize)
  const rows = tasks.data?.data ?? []

  const modelOptions = usage.by_model.map((g) => ({
    value: g.id,
    label: modelName(g.name || g.id),
  }))
  const accountOptions = usage.by_account.map((g) => ({
    value: g.id,
    label: g.name ? formatAccountLabel(g.name, masked) : "A removed account",
  }))

  const hasFilters = model !== "" || accountId !== ""
  const activeFilterCount = (model !== "" ? 1 : 0) + (accountId !== "" ? 1 : 0)

  return (
    <div className="flex min-w-0 flex-col gap-3">
      <p className="text-sm text-muted-foreground">
        Aggregated from retained usage rows (kept 31 days), combining gateway requests and worker
        turns.
      </p>
      <div className="flex flex-wrap items-center gap-2">
        <Select
          value={model || allFilterValue}
          onValueChange={(value) => {
            onFilterChange({
              ...filter,
              model: !value || value === allFilterValue ? "" : value,
            })
            onOffsetChange(0)
          }}
        >
          <SelectTrigger aria-label="Filter tasks by model" size="sm">
            <SelectValue>{model ? modelName(model) : "All models"}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={allFilterValue}>All models</SelectItem>
            {modelOptions.map((opt) => (
              <SelectItem key={opt.value} value={opt.value}>
                {opt.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        {accountOptions.length > 0 && (
          <Select
            value={accountId || allFilterValue}
            onValueChange={(value) => {
              onFilterChange({
                ...filter,
                accountId: !value || value === allFilterValue ? "" : value,
              })
              onOffsetChange(0)
            }}
          >
            <SelectTrigger aria-label="Filter tasks by account" size="sm">
              <SelectValue>
                {accountId
                  ? (accountOptions.find((a) => a.value === accountId)?.label ?? "Selected account")
                  : "All accounts"}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value={allFilterValue}>All accounts</SelectItem>
              {accountOptions.map((opt) => (
                <SelectItem key={opt.value} value={opt.value}>
                  {opt.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        )}
        {hasFilters && (
          <Button
            variant="ghost"
            size="sm"
            onClick={() => {
              onFilterChange({ model: "", accountId: "" })
              onOffsetChange(0)
            }}
          >
            <X data-icon="inline-start" />
            Clear filters ({activeFilterCount})
          </Button>
        )}
      </div>
      <ErrorAlert error={tasks.error} />

      {/* Desktop table */}
      <div className="hidden min-w-0 overflow-x-auto rounded-xl border bg-card md:block">
        <Table aria-label="Usage by Task">
          <TableHeader>
            <TableRow>
              <TableHead>Task / Chat</TableHead>
              <TableHead>Runtime &amp; model</TableHead>
              <TableHead>Account</TableHead>
              <TableHead>Last active</TableHead>
              <TableHead>
                <span className="block text-end">Activity</span>
              </TableHead>
              <TableHead>
                <span className="block text-end">In</span>
              </TableHead>
              <TableHead>
                <span className="block text-end">Cache</span>
              </TableHead>
              <TableHead>
                <span className="block text-end">Out</span>
              </TableHead>
              <TableHead>
                <span className="block text-end">Cost</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((row) => (
              <TableRow key={row.id}>
                <TableCell>
                  <RowTitle row={row} />
                </TableCell>
                <TableCell>
                  <RowRuntimeModel row={row} />
                </TableCell>
                <TableCell>
                  <RowAccount row={row} masked={masked} />
                </TableCell>
                <TableCell>
                  <RowTiming row={row} />
                </TableCell>
                <TableCell>
                  <span className="flex flex-col items-end whitespace-nowrap tabular-nums">
                    <span>{taskActivityLabel(row)}</span>
                    {row.failed > 0 && (
                      <span className="text-xs text-destructive">
                        {row.failed.toLocaleString()} failed
                      </span>
                    )}
                  </span>
                </TableCell>
                <TableCell>
                  <span className="block text-end tabular-nums">{tokens(row.prompt_tokens)}</span>
                </TableCell>
                <TableCell>
                  <span className="flex flex-col items-end whitespace-nowrap tabular-nums">
                    <span className="text-muted-foreground">{tokens(row.cached_tokens)} read</span>
                    <span className="text-xs text-muted-foreground">
                      {tokens(row.cache_write_tokens)} write
                    </span>
                  </span>
                </TableCell>
                <TableCell>
                  <span className="flex flex-col items-end whitespace-nowrap tabular-nums">
                    <span>{tokens(row.completion_tokens)}</span>
                    {row.reasoning_tokens > 0 && (
                      <span className="text-xs text-muted-foreground">
                        {tokens(row.reasoning_tokens)} reason
                      </span>
                    )}
                  </span>
                </TableCell>
                <TableCell>
                  <span className="block text-end tabular-nums">{taskCost(row)}</span>
                </TableCell>
              </TableRow>
            ))}
            {tasks.data && rows.length === 0 && (
              <TableRow>
                <TableCell colSpan={9}>
                  <p className="py-6 text-center text-muted-foreground">
                    {hasFilters
                      ? "No Task or chat matches the current filters."
                      : "No Task or chat usage in this period."}
                  </p>
                </TableCell>
              </TableRow>
            )}
          </TableBody>
        </Table>
      </div>

      {/* Phone card list */}
      <div aria-label="Usage by Task cards" className="flex flex-col gap-2 md:hidden">
        {rows.map((row) => (
          <article key={row.id} className="flex flex-col gap-2.5 rounded-xl border bg-card p-3">
            <div className="flex items-start justify-between gap-2">
              <div className="min-w-0 flex-1">
                <RowTitle row={row} />
              </div>
              <span className="shrink-0 text-sm font-medium tabular-nums">{taskCost(row)}</span>
            </div>
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
              <RowRuntimeModel row={row} compact />
              <RowAccount row={row} masked={masked} />
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
              <span
                className="tabular-nums"
                title={`Started ${timeFormat.format(new Date(row.started_at))}`}
              >
                <time dateTime={row.started_at}>
                  {shortTimeFormat.format(new Date(row.started_at))}
                </time>
                {" – "}
                <time dateTime={row.last_active_at}>
                  {timeFormat.format(new Date(row.last_active_at))}
                </time>
                {" · "}
                {duration(row.duration_ms)}
              </span>
              <span className="tabular-nums">
                {taskActivityLabel(row)}
                {row.failed > 0 && (
                  <span className="ms-1.5 text-destructive">
                    {row.failed.toLocaleString()} failed
                  </span>
                )}
              </span>
            </div>
            <dl className="grid grid-cols-5 gap-1.5 border-t pt-2 text-xs tabular-nums">
              <div>
                <dt className="text-muted-foreground">In</dt>
                <dd>{tokens(row.prompt_tokens)}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Read</dt>
                <dd className="text-muted-foreground">{tokens(row.cached_tokens)}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Write</dt>
                <dd className="text-muted-foreground">{tokens(row.cache_write_tokens)}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Out</dt>
                <dd>{tokens(row.completion_tokens)}</dd>
              </div>
              <div>
                <dt className="text-muted-foreground">Reason</dt>
                <dd className="text-muted-foreground">{tokens(row.reasoning_tokens)}</dd>
              </div>
            </dl>
          </article>
        ))}
        {tasks.data && rows.length === 0 && (
          <p className="rounded-xl border bg-card py-6 text-center text-sm text-muted-foreground">
            {hasFilters
              ? "No Task or chat matches the current filters."
              : "No Task or chat usage in this period."}
          </p>
        )}
      </div>

      {(offset > 0 || tasks.data?.has_more) && (
        <div className="flex items-center justify-end gap-2">
          <Button
            variant="outline"
            size="sm"
            disabled={offset === 0}
            onClick={() => onOffsetChange(Math.max(offset - pageSize, 0))}
          >
            <ChevronLeft data-icon="inline-start" />
            Newer
          </Button>
          <Button
            variant="outline"
            size="sm"
            disabled={!tasks.data?.has_more}
            onClick={() => onOffsetChange(offset + pageSize)}
          >
            Older
            <ChevronRight data-icon="inline-end" />
          </Button>
        </div>
      )}
    </div>
  )
}

function RowTitle({ row }: { row: GatewayTaskUsage }) {
  if (row.kind === "chat") {
    const bot = row.bot_name || "A removed Bot"
    const title = row.chat_title || "A removed chat"

    return (
      <div className="flex max-w-52 min-w-0 flex-col gap-0.5">
        <div className="flex flex-wrap items-center gap-1.5">
          <Badge variant="outline">{bot}</Badge>
          {row.chat_id ? (
            <Link
              to="/chats/$chatId"
              params={{ chatId: row.chat_id }}
              title={title}
              className="truncate font-medium text-foreground underline-offset-4 hover:underline"
            >
              {title}
            </Link>
          ) : (
            <span title={title} className="truncate font-medium text-muted-foreground">
              {title}
            </span>
          )}
        </div>
      </div>
    )
  }

  const title = row.task_title || "A removed Task"

  return (
    <div className="flex max-w-52 min-w-0 flex-col gap-0.5">
      <div className="flex flex-wrap items-center gap-1.5">
        {row.task_id ? (
          <Link
            to="/grid"
            search={{ task: row.task_id }}
            title={title}
            className="truncate font-medium text-foreground underline-offset-4 hover:underline"
          >
            {title}
          </Link>
        ) : (
          <span title={title} className="truncate font-medium text-muted-foreground">
            {title}
          </span>
        )}
        {row.running && <Badge variant="success">Running</Badge>}
      </div>
      {row.repository && (
        <span className="truncate text-xs text-muted-foreground">{row.repository}</span>
      )}
    </div>
  )
}

function RowRuntimeModel({ row, compact = false }: { row: GatewayTaskUsage; compact?: boolean }) {
  const rt = runtimeLabel(row.runtime)
  const extraModels = row.model_count > 1 ? ` +${row.model_count - 1}` : ""

  if (compact) {
    return (
      <span className="inline-flex items-center gap-1.5" title={row.model}>
        <RequestMark model={row.model} provider={row.provider} className="size-3.5 shrink-0" />
        <span>
          {rt ? `${rt} · ` : ""}
          {modelName(row.model)}
          {extraModels}
        </span>
      </span>
    )
  }

  return (
    <span className="inline-flex items-center gap-2" title={row.model}>
      <RequestMark model={row.model} provider={row.provider} className="size-4 shrink-0" />
      <span className="flex min-w-0 flex-col">
        <span className="whitespace-nowrap">
          {modelName(row.model)}
          {extraModels && <span className="text-xs text-muted-foreground">{extraModels}</span>}
        </span>
        {rt && <span className="text-xs text-muted-foreground">{rt}</span>}
      </span>
    </span>
  )
}

function RowAccount({ row, masked }: { row: GatewayTaskUsage; masked: boolean }) {
  const kind = runtimeKind(row.account_runtime) || providerKind(row.provider)
  const label = row.account_label
    ? formatAccountLabel(row.account_label, masked)
    : row.account_id
      ? "A removed account"
      : row.provider
  const extra = row.account_count > 1 ? ` +${row.account_count - 1}` : ""

  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      {kind && <ProviderMark kind={kind} className="size-3.5 shrink-0" />}
      <span>
        {label}
        {extra && <span className="text-xs text-muted-foreground">{extra}</span>}
      </span>
    </span>
  )
}

function RowTiming({ row }: { row: GatewayTaskUsage }) {
  return (
    <span className="flex flex-col whitespace-nowrap tabular-nums">
      <time dateTime={row.last_active_at}>{timeFormat.format(new Date(row.last_active_at))}</time>
      <span
        className="text-xs text-muted-foreground"
        title={`Started ${timeFormat.format(new Date(row.started_at))}`}
      >
        <time dateTime={row.started_at}>{shortTimeFormat.format(new Date(row.started_at))}</time>
        {" · "}
        {duration(row.duration_ms)}
      </span>
    </span>
  )
}
