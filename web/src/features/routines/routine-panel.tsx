import { Link } from "@tanstack/react-router"
import { Pause, Pencil, Play, Trash2, X, Zap } from "lucide-react"
import type { ReactNode } from "react"

import type { Routine } from "@/api/generated/types.gen"
import { useBotName } from "@/features/bots/use-bots"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import { PendingApprovals } from "@/features/approvals/approval-card"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Switch } from "@/components/ui/switch"
import { cn } from "@/lib/utils"

import { FixButton, StatusMark } from "./parts"
import { errorText } from "@/lib/server-error"
import {
  deliverWords,
  deliveryWords,
  eventRunBadge,
  kindLine,
  lastWhen,
  lasted,
  limitLine,
  nextWhen,
  routineStatus,
  runLine,
  startedByWords,
  statusWords,
  triggerChipLabel,
  triggerDetails,
} from "./routines-state"
import {
  useRemove,
  useRevoke,
  useRoutine,
  useRoutineAccess,
  useRoutineRuns,
  useRunNow,
  useSwitch,
} from "./use-routines"

// RoutinePanel is one Routine beside the list (issue #211). Adapted from OpenMausBot (Apache License 2.0,
// Copyright 2026 Milind Soni and OpenMausBot contributors, https://github.com/milind-soni/OpenMausBot;
// src/components/automations/AutomationPanel.tsx L54-152): the name and who it is for, the status with its one
// fix, what it does, its recent runs one line each that open their chat, and Run now, Pause or Resume, Edit and
// Delete at the foot. The runs come a page at a time with "Load more" and how many are shown of how many, after
// OpenClaw (MIT, Copyright (c) 2026 OpenClaw Foundation, https://github.com/openclaw/openclaw;
// ui/src/components/cron-jobs-pagination.tsx). Changed: it adds the schedule's facts, the script's text, what was
// allowed always with "Take back", and the Approvals its runs wait on.

export function RoutinePanel({
  routineId,
  onClose,
  onEdit,
  onRemoved,
  onAnswer,
}: {
  routineId: string
  onClose: () => void
  onEdit: (routine: Routine) => void
  onRemoved: () => void
  onAnswer: (routine: Routine) => void
}) {
  const routine = useRoutine(routineId)
  const r = routine.data
  // A Routine names its Bot by id; the panel shows its name (issue #466).
  const botName = useBotName(r?.bot ?? "")

  return (
    <aside
      aria-label="Routine"
      className="flex h-full w-full flex-col border-l bg-background sm:w-[min(400px,100vw)]"
    >
      <header className="flex items-start gap-3 border-b px-5 py-4">
        <div className="min-w-0 flex-1">
          <h2 className="truncate text-base leading-snug font-semibold">
            {r?.name ?? (routine.error ? "Routine" : "Loading…")}
          </h2>
          {r && (
            <p className="mt-0.5 truncate text-xs text-muted-foreground">
              {botName} · {kindLine(r)}
            </p>
          )}
        </div>
        <Button variant="ghost" size="icon-sm" aria-label="Close" onClick={onClose}>
          <X />
        </Button>
      </header>
      {routine.error ? (
        <p className="px-5 py-6 text-sm text-muted-foreground">
          This Routine could not be read. It may have been removed.
        </p>
      ) : r ? (
        <Body routine={r} onEdit={onEdit} onRemoved={onRemoved} onAnswer={onAnswer} />
      ) : null}
    </aside>
  )
}

function Body({
  routine,
  onEdit,
  onRemoved,
  onAnswer,
}: {
  routine: Routine
  onEdit: (routine: Routine) => void
  onRemoved: () => void
  onAnswer: (routine: Routine) => void
}) {
  const status = routineStatus(routine)
  const runNow = useRunNow()
  const flip = useSwitch()
  const access = useRoutineAccess()
  const remove = useRemove()
  const busy = runNow.isPending || flip.isPending || access.isPending
  const error = runNow.error ?? flip.error ?? access.error

  return (
    <>
      <div className="min-h-0 flex-1 space-y-5 overflow-y-auto px-5 py-4">
        <div className="flex flex-wrap items-center gap-2 text-sm" data-testid="routine-status">
          <StatusMark status={status} />
          <span className={cn("font-medium", status.state === "needs-you" && "text-needs-you")}>
            {statusWords[status.state]}
          </span>
          {(status.reason ?? routine.paused_reason) && (
            <span className="min-w-0 text-muted-foreground">
              {status.reason ?? routine.paused_reason}
            </span>
          )}
          <FixButton
            routine={routine}
            status={status}
            busy={busy}
            onAnswer={(r) =>
              r.last_run?.chat_id
                ? onAnswer(r)
                : document
                    .getElementById("routine-approvals")
                    ?.scrollIntoView({ behavior: "smooth", block: "start" })
            }
            onRun={(r) => runNow.mutate(r)}
          />
        </div>

        <p className="text-sm leading-relaxed">{routine.sentence}</p>

        <Facts routine={routine} />

        {routine.triggers && routine.triggers.length > 0 && (
          <Section title="Event triggers">
            <ul className="flex flex-col gap-1.5" data-testid="routine-triggers">
              {routine.triggers.map((t, i) => {
                const details = triggerDetails(t)
                return (
                  <li
                    key={t.id ?? `${t.source}-${t.kind}-${i}`}
                    className="flex flex-col gap-1 rounded-lg border px-3 py-2 text-xs"
                  >
                    <span className="flex items-center gap-1.5 font-medium">
                      <Zap className="size-3.5 text-primary" aria-hidden />
                      {triggerChipLabel(t)}
                    </span>
                    {details.length > 0 && (
                      <span className="text-muted-foreground">{details.join(" · ")}</span>
                    )}
                  </li>
                )
              })}
            </ul>
          </Section>
        )}

        {routine.kind === "prompt" && (
          <div className="flex items-center justify-between gap-3 rounded-lg border px-3 py-2 text-sm">
            <span>
              <span className="block font-medium">Read-only</span>
              <span id="routine-read-note" className="text-xs text-muted-foreground">
                Read your accounts without sending or changing anything; its check reads the same
                way. Results stay in the run’s chat.
              </span>
            </span>
            <Switch
              aria-label="Read-only"
              aria-describedby="routine-read-note"
              checked={routine.access === "read"}
              disabled={busy}
              onCheckedChange={(checked) =>
                access.mutate({ id: routine.id, access: checked ? "read" : "full" })
              }
            />
          </div>
        )}

        <div id="routine-approvals" className="flex flex-col gap-3 empty:hidden">
          <PendingApprovals routineId={routine.id} />
        </div>

        <Section title={routine.kind === "script" ? `Script · ${routine.script}` : "Prompt"}>
          <pre
            data-testid="routine-work"
            className="max-h-64 overflow-auto rounded-lg bg-muted px-3 py-2 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap"
          >
            {routine.kind === "script" ? routine.script_text : routine.prompt}
          </pre>
        </Section>

        {routine.access !== "read" && <Grants routine={routine} />}

        <Runs routine={routine} />

        {error && (
          <p role="alert" className="rounded-lg bg-failed-soft px-3 py-2 text-xs text-failed">
            {errorText(error)}
          </p>
        )}
      </div>

      <footer className="grid grid-cols-2 gap-2 border-t px-5 py-3.5">
        <Button disabled={busy} onClick={() => runNow.mutate(routine)}>
          <Play />
          {runNow.isPending ? "Starting…" : "Run now"}
        </Button>
        <Button variant="outline" disabled={busy} onClick={() => flip.mutate(routine)}>
          {routine.state === "on" ? <Pause /> : <Play />}
          {routine.state === "on" ? "Pause" : "Resume"}
        </Button>
        <Button variant="ghost" onClick={() => onEdit(routine)}>
          <Pencil />
          Edit
        </Button>
        <ConfirmDialog
          trigger={
            <Button variant="destructive">
              <Trash2 />
              Delete
            </Button>
          }
          title={`Delete ${routine.name}?`}
          consequence={`“${routine.sentence}” A run still going is stopped, and its runs are forgotten.`}
          action="Delete"
          run={() => remove.mutateAsync(routine)}
          onDone={onRemoved}
          done="Routine deleted"
        />
      </footer>
    </>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="flex flex-col gap-2">
      <h3 className="text-xs font-semibold tracking-wider text-muted-foreground uppercase">
        {title}
      </h3>
      {children}
    </section>
  )
}

function Facts({ routine }: { routine: Routine }) {
  const botName = useBotName(routine.bot)
  const rows: [string, ReactNode][] = [
    ["Schedule", routine.schedule.charAt(0).toUpperCase() + routine.schedule.slice(1)],
    [
      "Next run",
      routine.state === "on" && routine.next_run_at
        ? nextWhen(routine.next_run_at)
        : routine.state === "on" && routine.triggers?.length
          ? "On matching events"
          : "Not scheduled",
    ],
    ["Time limit", routine.kind === "script" ? limitLine(routine.timeout_seconds) : "1 hour"],
    [
      "Results",
      routine.access === "read" ? (
        "Each run’s chat only"
      ) : routine.deliver?.length ? (
        <Destinations key="results" routine={routine} />
      ) : routine.chat_id && routine.announce ? (
        <Link
          key="results"
          to="/chats/$chatId"
          params={{ chatId: routine.chat_id }}
          className="text-link hover:underline"
        >
          The chat it was made in
        </Link>
      ) : (
        "Told nowhere"
      ),
    ],
    ["Made by", routine.created_by === "bot" ? `${botName}, in a chat` : "You"],
  ]

  if (routine.skipped > 0) {
    rows.push([
      "Skipped",
      `${routine.skipped} time${routine.skipped === 1 ? "" : "s"} while a run still went${
        routine.last_skipped_at ? ` · last ${lastWhen(routine.last_skipped_at)}` : ""
      }`,
    ])
  }

  return (
    <dl className="grid grid-cols-[6rem_minmax(0,1fr)] gap-x-3 gap-y-1.5 text-sm">
      {rows.map(([term, value]) => (
        <div key={term} className="contents">
          <dt className="text-muted-foreground">{term}</dt>
          <dd className="min-w-0 break-words">{value}</dd>
        </div>
      ))}
    </dl>
  )
}

// Destinations are where a script Routine sends by itself (issue #1890), each with how its last delivery went.
function Destinations({ routine }: { routine: Routine }) {
  const last = routine.last_deliveries ?? []

  return (
    <span data-testid="routine-deliver" className="block">
      Sent by itself to
      <ul className="mt-0.5 flex flex-col gap-0.5">
        {(routine.deliver ?? []).map((to) => {
          const outcome = last.find((d) => d.to === to)
          const words = outcome && deliveryWords[outcome.delivery]

          return (
            <li key={to} data-testid="routine-target" className="wrap-anywhere">
              {deliverWords(to)}
              {words && (
                <span className="block text-xs text-muted-foreground">
                  <span className={cn("font-semibold", markTone[words.mark])}>{words.mark}</span>{" "}
                  Last: {words.text}
                  {outcome.error ? `: ${outcome.error}` : ""}
                </span>
              )}
            </li>
          )
        })}
      </ul>
      <span className="block text-xs text-muted-foreground">
        {routine.deliver_approved
          ? "As you set it, without asking each time. One not sent is told in its chat."
          : "Not sent: it changed since you set it. Set it again to send."}
      </span>
    </span>
  )
}

// Grants are what the owner allowed this Routine always; each can be taken back.
function Grants({ routine }: { routine: Routine }) {
  const revoke = useRevoke()

  if (routine.grants.length === 0) return null

  return (
    <Section title="Allowed always">
      <ul className="flex flex-col gap-1">
        {routine.grants.map((g) => (
          <li
            key={`${g.integration}:${g.label}:${g.action}`}
            className="flex items-center gap-2 rounded-lg border px-3 py-2 text-sm"
          >
            <span className="min-w-0 flex-1">
              <span className="block truncate">{g.action_name}</span>
              <span className="block truncate text-xs text-muted-foreground">
                {g.integration}:{g.label}
              </span>
            </span>
            <Button
              variant="outline"
              size="xs"
              focusableWhenDisabled={revoke.isPending}
              disabled={revoke.isPending}
              onClick={() => revoke.mutate({ routine, grant: g })}
            >
              {revoke.isPending && <Spinner data-icon="inline-start" />}
              Take back
            </Button>
          </li>
        ))}
      </ul>
      {revoke.error && (
        <p role="alert" className="text-xs text-destructive">
          {errorText(revoke.error)}
        </p>
      )}
    </Section>
  )
}

const markTone = {
  "✓": "text-done",
  "✗": "text-failed",
  "…": "text-running",
  "!": "text-needs-you",
}

// Runs lists the recent runs, one line each; a prompt run opens its chat.
function Runs({ routine }: { routine: Routine }) {
  const runs = useRoutineRuns(routine.id)
  const pages = runs.data?.pages ?? []
  const shown = pages.flatMap((p) => p.data)
  const total = Math.max(pages[0]?.total ?? 0, shown.length)

  return (
    <Section title="Recent runs">
      {runs.isPending ? (
        <p className="text-sm text-muted-foreground">Loading…</p>
      ) : shown.length === 0 ? (
        <p className="text-sm text-muted-foreground">It hasn't run yet.</p>
      ) : (
        <ul className="-mx-2 flex flex-col">
          {shown.map((run) => {
            const line = runLine(run)
            const eventBadge = eventRunBadge(run)
            const body = (
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <div className="flex items-baseline gap-2">
                  <span className="shrink-0 text-muted-foreground">{line.when}</span>
                  <span className={cn("shrink-0 font-semibold", markTone[line.mark])}>
                    {line.mark}
                  </span>
                  <span className="min-w-0 flex-1 truncate">{line.text}</span>
                </div>
                {eventBadge && (
                  <div
                    data-testid="run-event-badge"
                    className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground"
                  >
                    <Badge variant="secondary">
                      <Zap className="size-2.5" aria-hidden />
                      Event
                    </Badge>
                    {eventBadge.detail && <span>{eventBadge.detail}</span>}
                    {eventBadge.subject && (
                      <span className="truncate font-mono text-[11px]">{eventBadge.subject}</span>
                    )}
                  </div>
                )}
              </div>
            )
            const title = `${startedByWords[run.started_by]}${lasted(run) ? ` · took ${lasted(run)}` : ""}`
            const row = "flex w-full items-start gap-2 rounded-lg px-2 py-1.5 text-left text-sm"

            return (
              <li key={run.id} data-testid="run" data-state={run.state}>
                {run.chat_id ? (
                  <Link
                    to="/chats/$chatId"
                    params={{ chatId: run.chat_id }}
                    title={`Open · ${title}`}
                    className={cn(row, "hover:bg-accent")}
                  >
                    {body}
                  </Link>
                ) : (
                  <div title={title} className={row}>
                    {body}
                  </div>
                )}
              </li>
            )
          })}
        </ul>
      )}
      {shown.length > 0 && (
        <div className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
          <span>
            {shown.length} of {total} shown
          </span>
          {runs.hasNextPage && (
            <Button
              variant="outline"
              size="xs"
              disabled={runs.isFetchingNextPage}
              onClick={() => void runs.fetchNextPage()}
            >
              {runs.isFetchingNextPage ? "Loading…" : "Load more"}
            </Button>
          )}
        </div>
      )}
    </Section>
  )
}
