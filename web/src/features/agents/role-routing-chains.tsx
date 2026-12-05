import type { RoleRoutingChain, RoleRoutingEntry } from "@/api/generated/types.gen"
import { ModelMark } from "@/components/icons/model-mark"
import { RuntimeMark } from "@/components/icons/runtime-mark"
import { Badge } from "@/components/ui/badge"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { cn } from "@/lib/utils"

import { effortLabel, runtimeName } from "./profiles-state"
import {
  chainGroupLabel,
  entryEffort,
  entryModelIsId,
  entryModelTitle,
  entryUnavailable,
  groupChains,
  taskKindLabel,
} from "./role-routing-state"

// Role routing chains on the Agents cards, table and detail page (issue #2021). The per-kind table/list of Primary
// and ordered fallbacks follows oh-my-opencode (docs/guide/agent-model-matching.md:94-104: "The first rung your
// connected providers can serve wins"); dimming unavailable entries with the Accounts page's states follows
// web/src/features/models/models-screen.tsx and models-state.ts. Each entry shows the effort it runs with beside its
// model (issue #2155), as each rung of an oh-my-opencode chain names its own (agent-model-matching.md:102-157); the
// chain's heading names no effort.

// EntryEffort is an entry's effort badge, nothing when its runtime and model take none.
function EntryEffort({ entry }: { entry: RoleRoutingEntry }) {
  const label = entryEffort(entry)
  if (!label) return null
  return (
    <Badge variant="outline" data-testid="entry-effort">
      {label}
    </Badge>
  )
}

function CardEntryRow({ entry, index }: { entry: RoleRoutingEntry; index: number }) {
  const title = entryModelTitle(entry)
  const isId = entryModelIsId(entry)
  const unavailable = entryUnavailable(entry)

  return (
    <li
      data-testid="routing-entry"
      data-state={entry.state}
      className={cn("flex items-start gap-2", unavailable && "opacity-70")}
    >
      <span className="w-3.5 shrink-0 pt-0.5 text-xs text-muted-foreground tabular-nums">
        {index + 1}
      </span>
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <div className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5">
          <ModelMark name={entry.model} className="size-3.5 shrink-0" />
          <span className={cn("min-w-0 text-xs font-medium break-words", isId && "font-mono")}>
            {title}
          </span>
          {index === 0 && <Badge variant="secondary">Primary</Badge>}
        </div>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
          <span className="inline-flex items-center gap-1">
            <RuntimeMark runtime={entry.runtime} className="size-4" />
            <span>{runtimeName(entry.runtime)}</span>
          </span>
          <EntryEffort entry={entry} />
          {unavailable && (
            <Badge variant={unavailable.tone} title={unavailable.why}>
              {unavailable.label}
            </Badge>
          )}
        </div>
      </div>
    </li>
  )
}

// RoleRoutingCardChains renders a role's broad, narrow and quick chains inside its AgentCard.
export function RoleRoutingCardChains({ chains }: { chains: RoleRoutingChain[] }) {
  return (
    <div
      data-testid="role-routing-chains"
      className="flex flex-col gap-3 border-t border-border/60 px-5 pt-3 pb-4"
    >
      {groupChains(chains).map((group) => (
        <section
          key={group.kinds.join("-")}
          aria-label={`${chainGroupLabel(group, chains.length)} chain`}
          className="flex flex-col gap-1.5"
        >
          <h3 className="text-xs font-medium text-foreground">
            {chainGroupLabel(group, chains.length)}
          </h3>
          <ol className="flex flex-col gap-1.5">
            {group.entries.map((entry, index) => (
              <CardEntryRow
                key={`${entry.runtime}/${entry.provider}/${entry.model}/${entry.effort ?? ""}`}
                entry={entry}
                index={index}
              />
            ))}
          </ol>
        </section>
      ))}
    </div>
  )
}

// RoleRoutingTableSummary shows each Task kind's primary model and fallback count in the Agents table's Model cell,
// keeping the table narrow enough to fit on a desktop without horizontal scrolling.
export function RoleRoutingTableSummary({ chains }: { chains: RoleRoutingChain[] }) {
  return (
    <div className="flex flex-col gap-1">
      {groupChains(chains).map((group) => {
        const primary = group.entries[0]
        if (!primary) return null
        const unavailable = entryUnavailable(primary)
        const extra = group.entries.length - 1
        const label =
          group.kinds.length === chains.length && chains.length > 1
            ? "All"
            : group.kinds.map(taskKindLabel).join(", ")

        return (
          <div
            key={group.kinds.join("-")}
            className={cn("flex items-center gap-1.5 text-xs", unavailable && "opacity-70")}
          >
            <span className="shrink-0 text-muted-foreground">{label}:</span>
            <ModelMark name={primary.model} className="size-3.5 shrink-0" />
            <span className={cn("truncate", entryModelIsId(primary) && "font-mono")}>
              {entryModelTitle(primary)}
            </span>
            {primary.effort && (
              <span className="shrink-0 text-muted-foreground" data-testid="entry-effort">
                {effortLabel(primary.effort)}
              </span>
            )}
            {extra > 0 && (
              <span className="shrink-0 text-muted-foreground tabular-nums">+{extra}</span>
            )}
          </div>
        )
      })}
    </div>
  )
}

function DetailEntryRow({ entry, index }: { entry: RoleRoutingEntry; index: number }) {
  const title = entryModelTitle(entry)
  const isId = entryModelIsId(entry)
  const unavailable = entryUnavailable(entry)

  return (
    <li
      data-testid="routing-entry"
      data-state={entry.state}
      className={cn("flex items-start gap-2.5 px-3.5 py-2.5", unavailable && "opacity-70")}
    >
      <span className="w-4 shrink-0 pt-0.5 text-xs text-muted-foreground tabular-nums">
        {index + 1}
      </span>
      <div className="flex min-w-0 flex-1 flex-col gap-1 sm:flex-row sm:items-center sm:justify-between sm:gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <ModelMark name={entry.model} className="size-4 shrink-0" />
            <span className={cn("min-w-0 text-sm font-medium break-words", isId && "font-mono")}>
              {title}
            </span>
            {index === 0 && <Badge variant="secondary">Primary</Badge>}
          </div>
          <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-muted-foreground">
            <span className="inline-flex items-center gap-1.5">
              <RuntimeMark runtime={entry.runtime} className="size-4" />
              <span>{runtimeName(entry.runtime)}</span>
            </span>
            <span aria-hidden>·</span>
            <span className="break-all">{entry.provider}</span>
            <EntryEffort entry={entry} />
          </div>
        </div>
        {unavailable && (
          <div className="shrink-0">
            <Badge variant={unavailable.tone} title={unavailable.why}>
              {unavailable.label}
            </Badge>
          </div>
        )}
      </div>
    </li>
  )
}

// RoleRoutingDetail shows a role's full broad/narrow/quick chains on the agent detail page, read-only.
export function RoleRoutingDetail({
  chains,
  isPending,
  error,
}: {
  chains?: RoleRoutingChain[]
  isPending: boolean
  error: unknown
}) {
  return (
    <Field aria-labelledby="profile-role-routing-label">
      <FieldLabel id="profile-role-routing-label">Role routing</FieldLabel>
      {error ? (
        <p className="rounded-xl border bg-card px-4 py-3 text-sm text-destructive">
          Couldn&apos;t load role routing.
        </p>
      ) : isPending && !chains ? (
        <p className="rounded-xl border bg-card px-4 py-3 text-sm text-muted-foreground">
          Loading role routing…
        </p>
      ) : !chains || chains.length === 0 ? (
        <p className="rounded-xl border bg-card px-4 py-3 text-sm text-muted-foreground">
          No routing chains found for this role.
        </p>
      ) : (
        <div
          data-testid="role-routing-chains"
          className="flex flex-col divide-y overflow-hidden rounded-xl border bg-card"
        >
          {groupChains(chains).map((group) => (
            <section
              key={group.kinds.join("-")}
              aria-label={`${chainGroupLabel(group, chains.length)} chain`}
              className="flex flex-col"
            >
              <header className="border-b border-border/60 bg-muted/30 px-3.5 py-2">
                <h3 className="text-xs font-semibold text-foreground">
                  {chainGroupLabel(group, chains.length)}
                </h3>
              </header>
              <ol className="divide-y divide-border/60">
                {group.entries.map((entry, index) => (
                  <DetailEntryRow
                    key={`${entry.runtime}/${entry.provider}/${entry.model}/${entry.effort ?? ""}`}
                    entry={entry}
                    index={index}
                  />
                ))}
              </ol>
            </section>
          ))}
        </div>
      )}
      <FieldDescription>
        Read-only here. Change the chain with{" "}
        <code className="font-mono">hypomnema roles routing-apply</code>.
      </FieldDescription>
    </Field>
  )
}
