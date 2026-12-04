import { Telescope } from "lucide-react"
import { useState } from "react"

import type { Bot, LookAround, LookRun } from "@/api/generated/types.gen"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Button } from "@/components/ui/button"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { said } from "@/lib/said"
import { errorText } from "@/lib/server-error"
import { since } from "@/lib/time"

import { useBotLookAround, useSetBotLookAround, useStartBotLook } from "./use-bots"

// BotLookAround is a Bot's Look around (issue #1811), after Orca's Settings (src/shared/bots/bot-look-around.ts): a
// switch, how often, what to look for, and Look now, each saved at once as the Repositories part of this page is.
// A few times a day, 8 AM to 8 PM, the Bot reads what waits on the owner and suggests up to five next steps in his
// Inbox; the page says when it looks next, how its last looks went, and why the control plane turned it off.
export function BotLookAround({ bot }: { bot: Bot }) {
  const look = useBotLookAround(bot.id)
  const save = useSetBotLookAround()
  const start = useStartBotLook()
  const l = look.data

  return (
    <section aria-labelledby="bot-look-around" className="flex flex-col gap-3 border-t pt-4">
      <div className="flex items-center justify-between gap-3">
        <h3 id="bot-look-around" className="flex items-center gap-2 text-sm font-medium">
          <Telescope aria-hidden className="size-4 text-muted-foreground" />
          Look around
        </h3>
        {l && (
          <Switch
            aria-label={`Look around as ${bot.name}`}
            checked={l.on}
            disabled={save.isPending}
            onCheckedChange={(on) =>
              save.mutate(
                { id: bot.id, change: on && !l.zone ? { on, zone: browserZone() } : { on } },
                { onSuccess: () => said(on ? "Look around is on" : "Look around is off") },
              )
            }
          />
        )}
      </div>
      <p className="text-xs text-muted-foreground">
        A few times a day, from 8 AM to 8 PM, it reads what waits on you (Runs left open, pull
        requests, questions, stalled work, accounts taken off) and suggests up to five next steps in
        your Inbox. It only reads, on the explorer&apos;s models, and does nothing until you start a
        suggestion.
      </p>
      {look.isPending && <Spinner aria-label="Reading the look around" />}
      {look.error && (
        <Alert variant="destructive">
          <AlertDescription>{errorText(look.error)}</AlertDescription>
        </Alert>
      )}
      {/* Keyed by the focus kept, so a focus saved elsewhere starts the field again. */}
      {l && <LookSettings key={l.focus} bot={bot} look={l} />}
      {l?.stopped_reason && !l.on && (
        <Alert variant="destructive">
          <AlertDescription>
            The control plane turned it off: {l.stopped_reason}. Switch it on again once it is
            fixed.
          </AlertDescription>
        </Alert>
      )}
      {l && (
        <div className="flex flex-wrap items-center gap-3">
          <Button
            type="button"
            variant="outline"
            size="sm"
            focusableWhenDisabled={start.isPending}
            disabled={start.isPending || l.looks.some((r) => r.state === "running")}
            onClick={() =>
              start.mutate(bot.id, {
                onSuccess: () => said("Looking around; its suggestions come to your Inbox"),
              })
            }
          >
            {start.isPending && <Spinner data-icon="inline-start" />}
            Look now
          </Button>
          <span className="text-xs text-muted-foreground">{nextLine(l)}</span>
        </div>
      )}
      {start.error && (
        <Alert variant="destructive">
          <AlertDescription>{errorText(start.error)}</AlertDescription>
        </Alert>
      )}
      {l && l.looks.length > 0 && (
        <ul aria-label="Last looks" className="flex flex-col gap-1">
          {l.looks.slice(0, 3).map((r) => (
            <li key={r.id} className="text-xs text-muted-foreground">
              {lookLine(r)}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

function LookSettings({ bot, look }: { bot: Bot; look: LookAround }) {
  const save = useSetBotLookAround()
  const [focus, setFocus] = useState(look.focus)
  const zone = browserZone()

  return (
    <div className="flex flex-col gap-3">
      <Field>
        <FieldLabel htmlFor={`look-every-${bot.id}`}>How often</FieldLabel>
        <Select
          value={look.every}
          disabled={save.isPending}
          onValueChange={(every) =>
            every &&
            save.mutate(
              { id: bot.id, change: { every: every as LookAround["every"] } },
              { onSuccess: () => said("Look around saved") },
            )
          }
        >
          <SelectTrigger id={`look-every-${bot.id}`} width="full">
            <SelectValue>{(v: string) => everyNames[v as LookAround["every"]] ?? v}</SelectValue>
          </SelectTrigger>
          <SelectContent>
            {(["4h", "2h"] as const).map((every) => (
              <SelectItem key={every} value={every}>
                {everyNames[every]}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <FieldDescription>
          Its hours are read in {look.zone_used ?? (look.zone || "the control plane's zone")}.
          {zone && zone !== look.zone_used && (
            <>
              {" "}
              <button
                type="button"
                className="underline underline-offset-2 hover:text-foreground"
                disabled={save.isPending}
                onClick={() =>
                  save.mutate(
                    { id: bot.id, change: { zone } },
                    { onSuccess: () => said(`Look around reads ${zone} time`) },
                  )
                }
              >
                Use {zone}
              </button>
            </>
          )}
        </FieldDescription>
      </Field>
      <form
        aria-label="What it looks for"
        className="flex flex-col gap-2"
        onSubmit={(event) => {
          event.preventDefault()
          save.mutate(
            { id: bot.id, change: { focus } },
            { onSuccess: () => said("Look around saved") },
          )
        }}
      >
        <Field>
          <FieldLabel htmlFor={`look-focus-${bot.id}`}>What it looks for</FieldLabel>
          <Textarea
            id={`look-focus-${bot.id}`}
            rows={2}
            maxLength={500}
            placeholder="Anything waiting on you"
            value={focus}
            onChange={(event) => {
              save.reset()
              setFocus(event.target.value)
            }}
          />
        </Field>
        {focus.trim() !== look.focus && (
          <div>
            <Button type="submit" variant="outline" size="sm" disabled={save.isPending}>
              {save.isPending && <Spinner data-icon="inline-start" />}
              Save
            </Button>
          </div>
        )}
      </form>
      {save.error && (
        <Alert variant="destructive">
          <AlertDescription>{errorText(save.error)}</AlertDescription>
        </Alert>
      )}
    </div>
  )
}

const everyNames: Record<LookAround["every"], string> = {
  "4h": "Every 4 hours: 8 AM, noon, 4 PM and 8 PM",
  "2h": "Every 2 hours, 8 AM to 8 PM",
}

// browserZone is the owner's zone, as his browser says it; the control plane may run in another.
function browserZone(): string {
  return Intl.DateTimeFormat().resolvedOptions().timeZone ?? ""
}

const at = new Intl.DateTimeFormat(undefined, {
  weekday: "short",
  hour: "numeric",
  minute: "2-digit",
})

function nextLine(l: LookAround): string {
  if (!l.on) return "Off: it looks only when you press Look now."
  if (!l.next_look_at) return ""

  return `Next look ${at.format(new Date(l.next_look_at))}.`
}

function lookLine(r: LookRun): string {
  const when = since(r.started_at)
  const how = r.started_by === "manual" ? "by hand" : "on schedule"

  switch (r.state) {
    case "running":
      return `Looking now (${how}, started ${when}).`
    case "succeeded":
      return r.facts === 0
        ? `Looked ${when} ${how}: nothing waits on you.`
        : `Looked ${when} ${how}: found ${r.facts}, suggested ${r.suggested}.`
    case "held":
      return `Looked ${when} ${how}: its models had used up their limit; it waits and catches up.`
    default:
      return `Looked ${when} ${how} and failed: ${r.error ?? "unknown"}`
  }
}
