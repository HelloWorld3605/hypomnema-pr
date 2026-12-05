import type {
  Routine,
  RoutineDelivery,
  RoutineEventTrigger,
  RoutineRun,
} from "@/api/generated/types.gen"

// What the Routines pages say about a Routine and its runs, apart from how they draw it (issue #211). The status, its
// one fix, the grey status line and a run's one line are adapted from OpenMausBot (Apache License 2.0, Copyright
// 2026 Milind Soni and OpenMausBot contributors, https://github.com/milind-soni/OpenMausBot; src/lib/automations.ts
// L106-121, automationStatus L264-279, orderAutomations L290-298, statusLine L308-324, runLine L327-343, and its
// English words, src/locales/en.json). Changed: a Routine is on or paused and never done; its failures in a row
// are the server's count, not counted from the runs on the page; a problem run's reason is the run's error.

export type Status = {
  state: "working" | "paused" | "needs-you"
  reason?: string
  // fix is the one thing that mends what "Needs you" names.
  fix?: "answer" | "run"
}

export const statusWords: Record<Status["state"], string> = {
  working: "On",
  paused: "Paused",
  "needs-you": "Needs you",
}

export const fixWords: Record<NonNullable<Status["fix"]>, string> = {
  answer: "Answer",
  run: "Run now",
}

// routineStatus: a paused Routine is paused; one whose run waits for the owner's answer, or that failed twice or
// more in a row, needs him; any other is on.
export function routineStatus(routine: Pick<Routine, "state" | "failures" | "last_run">): Status {
  if (routine.state === "paused") return { state: "paused" }
  if (routine.last_run?.state === "waiting") {
    return { state: "needs-you", reason: "A run waits for your answer.", fix: "answer" }
  }
  if (routine.failures >= 2) {
    return {
      state: "needs-you",
      reason: `It didn't finish the last ${routine.failures} times.`,
      fix: "run",
    }
  }

  return { state: "working" }
}

const rank: Record<Status["state"], number> = { "needs-you": 0, working: 1, paused: 2 }

// orderRoutines puts the ones that need the owner first, then those on, then the paused; within each, the soonest
// next run, then by name.
export function orderRoutines<T extends Routine>(routines: readonly T[]): T[] {
  const next = (r: Routine) => (r.next_run_at ? new Date(r.next_run_at).getTime() : Infinity)

  return [...routines].sort(
    (a, b) =>
      rank[routineStatus(a).state] - rank[routineStatus(b).state] ||
      next(a) - next(b) ||
      a.name.localeCompare(b.name),
  )
}

const day = 24 * 60 * 60 * 1000
const startOfDay = (at: number) => new Date(at).setHours(0, 0, 0, 0)
const clock = (at: number) =>
  new Date(at).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" })

// nextWhen says when something comes: "today 9:00 AM", "tomorrow 9:00 AM", "Monday 9:00 AM", or "Nov 23".
export function nextWhen(iso: string, now = Date.now()) {
  const at = new Date(iso).getTime()
  const days = Math.round((startOfDay(at) - startOfDay(now)) / day)
  if (days <= 0) return `today ${clock(at)}`
  if (days === 1) return `tomorrow ${clock(at)}`
  if (days < 7) {
    return `${new Date(at).toLocaleDateString(undefined, { weekday: "long" })} ${clock(at)}`
  }

  return new Date(at).toLocaleDateString(undefined, { month: "short", day: "numeric" })
}

// lastWhen says when something was: "today 9:02 AM", "yesterday", "Mon 9:02 AM", or "Nov 3".
export function lastWhen(iso: string, now = Date.now()) {
  const at = new Date(iso).getTime()
  const days = Math.round((startOfDay(now) - startOfDay(at)) / day)
  if (days <= 0) return `today ${clock(at)}`
  if (days === 1) return "yesterday"
  if (days < 7) {
    return `${new Date(at).toLocaleDateString(undefined, { weekday: "short" })} ${clock(at)}`
  }

  return new Date(at).toLocaleDateString(undefined, { month: "short", day: "numeric" })
}

export const capital = (text: string) => text.charAt(0).toUpperCase() + text.slice(1)

const problem = (run: Pick<RoutineRun, "state">) =>
  run.state === "failed" || run.state === "canceled"

// statusLine is the grey line under a Routine's sentence: "On · last ran today 9:02 AM · next: today 10:00 AM",
// or "First run today 10:00 AM" before it has run.
export function statusLine(routine: Routine, now = Date.now()) {
  const status = routineStatus(routine)
  const latest = routine.last_run

  if (!latest && status.state === "working" && routine.next_run_at) {
    return `First run ${nextWhen(routine.next_run_at, now)}`
  }

  const parts = [statusWords[status.state]]
  if (status.state === "paused" && routine.paused_reason) parts.push(routine.paused_reason)
  if (latest?.state === "running") parts.push("running now")
  else if (latest)
    parts.push(`last ran ${lastWhen(latest.started_at, now)}${problem(latest) ? " ✗" : ""}`)
  else parts.push("hasn't run yet")
  if (routine.state === "on" && routine.next_run_at) {
    parts.push(`next: ${nextWhen(routine.next_run_at, now)}`)
  }

  return parts.join(" · ")
}

export type RunLine = { when: string; mark: "✓" | "✗" | "…" | "!"; text: string }

const firstLine = (text: string | undefined) =>
  (text ?? "")
    .split("\n")
    .map((line) => line.trim())
    .find(Boolean) ?? ""
const short = (text: string) => (text.length > 110 ? `${text.slice(0, 109).trimEnd()}…` : text)

// runLine says one run in plain words: when, a mark, and its one-line result or reason.
export function runLine(run: RoutineRun, now = Date.now()): RunLine {
  const when = capital(lastWhen(run.started_at, now))

  switch (run.state) {
    case "succeeded":
      // A script Routine's output delivered outside Hypomnema (issue #1890): what became of it is the run's news.
      switch (run.delivery) {
        case "not_delivered":
          return { when, mark: "✗", text: `Not delivered: ${short(firstLine(missedWords(run)))}` }
        case "unknown":
          return { when, mark: "!", text: "Maybe delivered: look in the chat before sending again" }
        case "delivered":
          return { when, mark: "✓", text: `Delivered: ${short(firstLine(run.output))}` }
        case "empty":
          return { when, mark: "✓", text: "Nothing to send" }
      }
      return { when, mark: "✓", text: short(firstLine(run.output)) || "Done" }
    case "waiting":
      return { when, mark: "!", text: "It's waiting for your answer." }
    case "running":
      return { when, mark: "…", text: "running now" }
    case "canceled": {
      const reason = short(firstLine(run.error))
      return { when, mark: "✗", text: reason ? `Stopped: ${reason}` : "Stopped" }
    }
    case "failed":
      return { when, mark: "✗", text: short(firstLine(run.error)) || "It didn't finish" }
  }
}

export const startedByWords: Record<RoutineRun["started_by"], string> = {
  schedule: "by the schedule",
  manual: "by hand",
  event: "by an event",
}

export const triggerSourceLabels: Record<RoutineEventTrigger["source"], string> = {
  github: "GitHub",
  inbox: "Inbox",
}

export const eventKindsBySource: Record<
  RoutineEventTrigger["source"],
  { value: string; label: string }[]
> = {
  github: [
    { value: "pr_opened", label: "PR opened" },
    { value: "pr_pushed", label: "PR pushed" },
    { value: "pr_merged", label: "PR merged" },
    { value: "pr_closed", label: "PR closed" },
    { value: "ci_failed", label: "CI failed" },
    { value: "ci_passed", label: "CI passed" },
    { value: "issue_opened", label: "Issue opened" },
    { value: "issue_labeled", label: "Issue labeled" },
    { value: "comment", label: "Comment" },
    { value: "review_submitted", label: "Review submitted" },
  ],
  inbox: [{ value: "item_created", label: "Item created" }],
}

export function triggerChipLabel(trigger: RoutineEventTrigger) {
  const source = triggerSourceLabels[trigger.source] ?? trigger.source
  return `${source} · ${trigger.kind}`
}

export function triggerDetails(trigger: RoutineEventTrigger): string[] {
  const parts: string[] = []
  if (trigger.in?.length) parts.push(`in ${trigger.in.join(", ")}`)
  if (trigger.subject) parts.push(`subject ${trigger.subject}`)
  if (trigger.label) parts.push(`label ${trigger.label}`)
  if (trigger.text_contains) parts.push(`contains “${trigger.text_contains}”`)
  if (trigger.from?.length) parts.push(`from ${trigger.from.join(", ")}`)
  if (trigger.except_from?.length) parts.push(`except ${trigger.except_from.join(", ")}`)
  if (trigger.from_owner) parts.push("including your own")
  if (trigger.debounce_seconds) parts.push(`debounce ${trigger.debounce_seconds}s`)
  return parts
}

export function eventRunBadge(
  run: Pick<RoutineRun, "started_by" | "event_source" | "event_kind" | "event_subject">,
) {
  if (run.started_by !== "event") return null
  const source = run.event_source
    ? (triggerSourceLabels[run.event_source as RoutineEventTrigger["source"]] ?? run.event_source)
    : ""
  const kind = run.event_kind ?? ""
  const detail = source && kind ? `${source} · ${kind}` : source || kind
  return {
    detail,
    subject: run.event_subject || "",
  }
}

// kindLine says what a Routine runs: a prompt, or its script's file.
export function kindLine(routine: Pick<Routine, "kind" | "script">) {
  return routine.kind === "script" ? `Script ${routine.script ?? ""}`.trim() : "Prompt"
}

// lasted says how long a run took: "4s", "2m 5s", "1h 3m"; nothing for a run that has not ended.
export function lasted(run: Pick<RoutineRun, "started_at" | "ended_at">) {
  if (!run.ended_at) return ""

  const seconds = Math.max(
    0,
    Math.round((new Date(run.ended_at).getTime() - new Date(run.started_at).getTime()) / 1000),
  )
  if (seconds < 60) return `${seconds}s`

  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return seconds % 60 ? `${minutes}m ${seconds % 60}s` : `${minutes}m`

  const hours = Math.floor(minutes / 60)

  return minutes % 60 ? `${hours}h ${minutes % 60}m` : `${hours}h`
}

// limitLine says how long a run may take: "10 minutes".
export function limitLine(seconds: number) {
  if (seconds % 3600 === 0) return seconds === 3600 ? "1 hour" : `${seconds / 3600} hours`
  if (seconds % 60 === 0) return seconds === 60 ? "1 minute" : `${seconds / 60} minutes`

  return `${seconds} seconds`
}

const integrationNames: Record<string, string> = { whatsapp: "WhatsApp", zalo: "Zalo" }

// deliverWords says where a Routine delivers outside Hypomnema (issue #1890), from "whatsapp:main:<chat id>":
// "WhatsApp main · <chat id>".
export function deliverWords(deliver: string) {
  const [integration = "", label = "", ...chat] = deliver.split(":")
  return `${integrationNames[integration] ?? integration} ${label} · ${chat.join(":")}`
}

// deliveryWords says how a run went to one destination (issue #1890, row 6).
export const deliveryWords: Record<
  RoutineDelivery["delivery"],
  { mark: RunLine["mark"]; text: string }
> = {
  delivered: { mark: "✓", text: "Delivered" },
  not_delivered: { mark: "✗", text: "Not delivered" },
  unknown: { mark: "!", text: "Maybe delivered" },
  empty: { mark: "✓", text: "Nothing to send" },
}

// missed are the destinations a run did not reach, or may not have: each with why.
export function missed(run: RoutineRun) {
  return (run.deliveries ?? []).filter(
    (d) => d.delivery === "not_delivered" || d.delivery === "unknown",
  )
}

// missedWords says where a run was not delivered and why, the first destination it missed, and how many more.
function missedWords(run: RoutineRun) {
  const [first, ...rest] = missed(run).filter((d) => d.delivery === "not_delivered")
  if (!first) return ""

  return `${deliverWords(first.to)}: ${first.error ?? ""}${rest.length ? ` (and ${rest.length} more)` : ""}`
}
