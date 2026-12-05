import { ChevronDown, ChevronRight, Plus, Trash2, Zap } from "lucide-react"
import { useState } from "react"

import type { RoutineEventTrigger } from "@/api/generated/types.gen"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"

import { eventKindsBySource, triggerSourceLabels } from "./routines-state"
import {
  hasAnyTriggerFilter,
  maxTriggers,
  newTriggerDraft,
  type TriggerDraft,
} from "./trigger-draft"

// TriggerFields edits a Routine's declarative event triggers (issue #1983).
// Follows Orca's event trigger editor model (src/shared/automation-event-triggers.ts): source + kind
// with optional structured filters and per-trigger debounce.

export function TriggerFields({
  value,
  onChange,
}: {
  value: TriggerDraft[]
  onChange: (next: TriggerDraft[]) => void
}) {
  const add = () => {
    if (value.length >= maxTriggers) return
    onChange([...value, newTriggerDraft()])
  }

  const updateAt = (index: number, patch: Partial<TriggerDraft>) => {
    onChange(value.map((item, i) => (i === index ? { ...item, ...patch } : item)))
  }

  const removeAt = (index: number) => {
    onChange(value.filter((_, i) => i !== index))
  }

  return (
    <div className="flex flex-col gap-2.5">
      <div className="flex items-center justify-between gap-2">
        <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
          <Zap className="size-3.5" aria-hidden />
          Start when matching GitHub or Inbox events arrive.
        </span>
        <Button
          type="button"
          variant="outline"
          size="xs"
          disabled={value.length >= maxTriggers}
          onClick={add}
        >
          <Plus />
          Add trigger
        </Button>
      </div>

      {value.length > 0 && (
        <ul className="flex flex-col gap-2.5" aria-label="Event triggers">
          {value.map((trigger, index) => (
            <TriggerRow
              key={trigger.id ?? `trigger-${index}`}
              index={index}
              trigger={trigger}
              onChange={(patch) => updateAt(index, patch)}
              onRemove={() => removeAt(index)}
            />
          ))}
        </ul>
      )}
    </div>
  )
}

function TriggerRow({
  index,
  trigger,
  onChange,
  onRemove,
}: {
  index: number
  trigger: TriggerDraft
  onChange: (patch: Partial<TriggerDraft>) => void
  onRemove: () => void
}) {
  const [showFilters, setShowFilters] = useState(() => hasAnyTriggerFilter(trigger))
  const kinds = eventKindsBySource[trigger.source]
  const canFromOwner = trigger.source === "github" && trigger.kind === "pr_opened"

  const handleSourceChange = (next: string | null) => {
    if (!next) return
    const source = next as RoutineEventTrigger["source"]
    const firstKind = eventKindsBySource[source][0]?.value ?? ""
    onChange({
      source,
      kind: firstKind,
      ...(source !== "github" ? { label: "", fromOwner: false } : {}),
    })
  }

  const handleKindChange = (next: string | null) => {
    if (!next) return
    onChange({
      kind: next,
      ...(next !== "pr_opened" ? { fromOwner: false } : {}),
    })
  }

  return (
    <li
      data-testid={`trigger-row-${index}`}
      className="flex flex-col gap-2.5 rounded-lg border bg-card/50 p-3"
    >
      <div className="flex flex-wrap items-center gap-2">
        <div className="w-32">
          <Select value={trigger.source} onValueChange={handleSourceChange}>
            <SelectTrigger size="sm" width="full" aria-label={`Trigger ${index + 1} source`}>
              <SelectValue>
                {(v: string) => triggerSourceLabels[v as RoutineEventTrigger["source"]] ?? v}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="github">GitHub</SelectItem>
              <SelectItem value="inbox">Inbox</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <div className="min-w-40 flex-1">
          <Select value={trigger.kind} onValueChange={handleKindChange}>
            <SelectTrigger size="sm" width="full" aria-label={`Trigger ${index + 1} event`}>
              <SelectValue>
                {(v: string) => kinds.find((k) => k.value === v)?.label ?? v}
              </SelectValue>
            </SelectTrigger>
            <SelectContent>
              {kinds.map((k) => (
                <SelectItem key={k.value} value={k.value}>
                  {k.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>

        <Button
          type="button"
          variant="ghost"
          size="xs"
          onClick={() => setShowFilters((v) => !v)}
          aria-expanded={showFilters}
        >
          {showFilters ? (
            <ChevronDown className="size-3.5" />
          ) : (
            <ChevronRight className="size-3.5" />
          )}
          Filters
        </Button>

        <Button
          type="button"
          variant="ghost"
          size="icon-xs"
          aria-label={`Remove trigger ${index + 1}`}
          onClick={onRemove}
        >
          <Trash2 />
        </Button>
      </div>

      {showFilters && (
        <div className="grid gap-3 border-t pt-2.5 sm:grid-cols-2">
          <Field>
            <FieldLabel htmlFor={`trigger-${index}-in`}>
              {trigger.source === "github" ? "Repositories" : "Sources"}
            </FieldLabel>
            <Input
              id={`trigger-${index}-in`}
              value={trigger.inText}
              onChange={(e) => onChange({ inText: e.target.value })}
              placeholder={trigger.source === "github" ? "owner/repo, owner/other" : "gmail, lark"}
            />
          </Field>

          <Field>
            <FieldLabel htmlFor={`trigger-${index}-subject`}>Subject</FieldLabel>
            <Input
              id={`trigger-${index}-subject`}
              value={trigger.subject}
              onChange={(e) => onChange({ subject: e.target.value })}
              placeholder="owner/repo#42"
            />
          </Field>

          {trigger.source === "github" && (
            <Field>
              <FieldLabel htmlFor={`trigger-${index}-label`}>Label</FieldLabel>
              <Input
                id={`trigger-${index}-label`}
                value={trigger.label}
                onChange={(e) => onChange({ label: e.target.value })}
                placeholder="bug"
              />
            </Field>
          )}

          <Field>
            <FieldLabel htmlFor={`trigger-${index}-text`}>Text contains</FieldLabel>
            <Input
              id={`trigger-${index}-text`}
              value={trigger.textContains}
              onChange={(e) => onChange({ textContains: e.target.value })}
              placeholder="urgent"
            />
          </Field>

          <Field>
            <FieldLabel htmlFor={`trigger-${index}-from`}>From actors</FieldLabel>
            <Input
              id={`trigger-${index}-from`}
              value={trigger.fromText}
              onChange={(e) => onChange({ fromText: e.target.value })}
              placeholder="alice, bob"
            />
          </Field>

          <Field>
            <FieldLabel htmlFor={`trigger-${index}-except`}>Except actors</FieldLabel>
            <Input
              id={`trigger-${index}-except`}
              value={trigger.exceptFromText}
              onChange={(e) => onChange({ exceptFromText: e.target.value })}
              placeholder="dependabot"
            />
          </Field>

          <Field>
            <FieldLabel htmlFor={`trigger-${index}-debounce`}>Debounce (seconds)</FieldLabel>
            <Input
              id={`trigger-${index}-debounce`}
              type="number"
              min={0}
              max={3600}
              step={1}
              value={trigger.debounceSeconds}
              onChange={(e) => onChange({ debounceSeconds: e.target.value })}
              placeholder="30"
            />
            <FieldDescription>Coalesce rapid events before starting a run.</FieldDescription>
          </Field>

          {canFromOwner && (
            <div className="flex items-center justify-between gap-2 self-end rounded-md border px-2.5 py-2 text-xs">
              <label htmlFor={`trigger-${index}-from-owner`} className="font-medium">
                Include your own PRs
              </label>
              <Switch
                id={`trigger-${index}-from-owner`}
                checked={trigger.fromOwner}
                onCheckedChange={(checked) => onChange({ fromOwner: checked })}
              />
            </div>
          )}
        </div>
      )}
    </li>
  )
}
