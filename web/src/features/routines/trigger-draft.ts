import type { RoutineEventTrigger } from "@/api/generated/types.gen"

// TriggerDraft is the form's editable representation of a Routine's declarative event trigger (issue #1983).
export type TriggerDraft = {
  id?: string
  source: RoutineEventTrigger["source"]
  kind: string
  inText: string
  subject: string
  label: string
  textContains: string
  fromText: string
  exceptFromText: string
  fromOwner: boolean
  debounceSeconds: string
  maxWaitSeconds?: number
}

export const maxTriggers = 20

export function newTriggerDraft(): TriggerDraft {
  return {
    source: "github",
    kind: "pr_opened",
    inText: "",
    subject: "",
    label: "",
    textContains: "",
    fromText: "",
    exceptFromText: "",
    fromOwner: false,
    debounceSeconds: "",
  }
}

export function triggerDraftsOf(triggers: RoutineEventTrigger[] | undefined): TriggerDraft[] {
  return (triggers ?? []).map((t) => ({
    id: t.id,
    source: t.source,
    kind: t.kind,
    inText: (t.in ?? []).join(", "),
    subject: t.subject ?? "",
    label: t.label ?? "",
    textContains: t.text_contains ?? "",
    fromText: (t.from ?? []).join(", "),
    exceptFromText: (t.except_from ?? []).join(", "),
    fromOwner: Boolean(t.from_owner),
    debounceSeconds: t.debounce_seconds ? String(t.debounce_seconds) : "",
    maxWaitSeconds: t.max_wait_seconds,
  }))
}

function parseList(raw: string): string[] | undefined {
  const items = raw
    .split(",")
    .map((s) => s.trim())
    .filter(Boolean)
  return items.length > 0 ? items : undefined
}

export function triggersOf(drafts: TriggerDraft[]): RoutineEventTrigger[] | undefined {
  if (drafts.length === 0) return undefined

  return drafts.map((d) => {
    const debounce = d.debounceSeconds.trim() ? Number(d.debounceSeconds.trim()) : 0
    const canFromOwner = d.source === "github" && d.kind === "pr_opened"

    return {
      ...(d.id ? { id: d.id } : {}),
      source: d.source,
      kind: d.kind,
      ...(parseList(d.inText) ? { in: parseList(d.inText) } : {}),
      ...(d.subject.trim() ? { subject: d.subject.trim() } : {}),
      ...(d.source === "github" && d.label.trim() ? { label: d.label.trim() } : {}),
      ...(d.textContains.trim() ? { text_contains: d.textContains.trim() } : {}),
      ...(parseList(d.fromText) ? { from: parseList(d.fromText) } : {}),
      ...(parseList(d.exceptFromText) ? { except_from: parseList(d.exceptFromText) } : {}),
      ...(canFromOwner && d.fromOwner ? { from_owner: true } : {}),
      ...(debounce > 0 ? { debounce_seconds: debounce } : {}),
      ...(debounce > 0 && d.maxWaitSeconds && d.maxWaitSeconds >= debounce
        ? { max_wait_seconds: d.maxWaitSeconds }
        : {}),
    }
  })
}

export function hasAnyTriggerFilter(d: TriggerDraft): boolean {
  return Boolean(
    d.inText.trim() ||
    d.subject.trim() ||
    d.label.trim() ||
    d.textContains.trim() ||
    d.fromText.trim() ||
    d.exceptFromText.trim() ||
    d.fromOwner ||
    d.debounceSeconds.trim(),
  )
}
