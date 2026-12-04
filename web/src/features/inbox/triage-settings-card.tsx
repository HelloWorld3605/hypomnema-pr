import { useForm } from "@tanstack/react-form"
import { ChevronDown } from "lucide-react"
import { useState } from "react"
import { z } from "zod"

import type { InboxTriageSettings, InboxTriageSettingsInput } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { toast } from "@/components/ui/toast"
import { errorText } from "@/lib/server-error"

import { useSaveTriageSettings, useTriageSettings } from "./use-triage-settings"

const linesOf = (v: string) =>
  v
    .split(/\r?\n/)
    .map((s) => s.trim())
    .filter(Boolean)

const formSchema = z.object({
  owner_names: z.string(),
  no_reply: z.string(),
  gmail_query: z.string(),
  list_headers: z.string(),
  per_run: z.number().int().min(1).max(100),
  drop_lark_apps: z.boolean(),
  triage_decisions: z.boolean(),
  first_look_back_minutes: z.number().int().min(1).max(10080),
  per_source: z.number().int().min(1).max(5000),
  lark_chats: z.number().int().min(1).max(5000),
  lark_messages: z.number().int().min(1).max(50000),
  lark_idle_stop: z.number().int().min(1).max(500),
  lark_search_pages: z.number().int().min(1).max(200),
  scan_messages: z.number().int().min(1).max(50000),
  print_bytes: z.number().int().min(1000).max(16000),
})

// TriageSettingsCard edits the owner's filter rules and caps for the secretary triage Go pre-check (issue #1814).
export function TriageSettingsCard() {
  const settings = useTriageSettings()

  return (
    <Card>
      <CardHeader>
        <CardTitle>Triage filters</CardTitle>
        <CardDescription>
          Filter rules and batch limits for the secretary triage pre-check.
        </CardDescription>
      </CardHeader>
      <CardContent>
        {settings.error ? (
          <ErrorAlert error={settings.error} />
        ) : settings.isPending || !settings.data ? (
          <div className="flex justify-center py-6">
            <Spinner />
          </div>
        ) : (
          <TriageSettingsForm key={settings.data.updated_at ?? "default"} initial={settings.data} />
        )}
      </CardContent>
    </Card>
  )
}

function TriageSettingsForm({ initial }: { initial: InboxTriageSettings }) {
  const save = useSaveTriageSettings()
  const [advancedOpen, setAdvancedOpen] = useState(false)

  const form = useForm({
    defaultValues: {
      owner_names: (initial.owner_names ?? []).join("\n"),
      no_reply: (initial.no_reply ?? []).join("\n"),
      gmail_query: initial.gmail_query ?? "",
      list_headers: (initial.list_headers ?? []).join("\n"),
      per_run: initial.per_run ?? 15,
      drop_lark_apps: initial.drop_lark_apps ?? true,
      triage_decisions: initial.triage_decisions ?? false,
      first_look_back_minutes: initial.first_look_back_minutes ?? 60,
      per_source: initial.per_source ?? 200,
      lark_chats: initial.lark_chats ?? 300,
      lark_messages: initial.lark_messages ?? 3000,
      lark_idle_stop: initial.lark_idle_stop ?? 10,
      lark_search_pages: initial.lark_search_pages ?? 20,
      scan_messages: initial.scan_messages ?? 5000,
      print_bytes: initial.print_bytes ?? 14000,
    },
    validators: { onSubmit: formSchema },
    onSubmit: async ({ value }) => {
      const parsed = formSchema.parse(value)
      const body: InboxTriageSettingsInput = {
        owner_names: linesOf(parsed.owner_names),
        no_reply: linesOf(parsed.no_reply),
        gmail_query: parsed.gmail_query.trim(),
        list_headers: linesOf(parsed.list_headers),
        per_run: parsed.per_run,
        drop_lark_apps: parsed.drop_lark_apps,
        triage_decisions: parsed.triage_decisions,
        first_look_back_minutes: parsed.first_look_back_minutes,
        per_source: parsed.per_source,
        lark_chats: parsed.lark_chats,
        lark_messages: parsed.lark_messages,
        lark_idle_stop: parsed.lark_idle_stop,
        lark_search_pages: parsed.lark_search_pages,
        scan_messages: parsed.scan_messages,
        print_bytes: parsed.print_bytes,
      }
      try {
        await save.mutateAsync({ body })
        toast.add({ title: "Triage filters saved." })
      } catch (err) {
        toast.add({ title: errorText(err), type: "error" })
      }
    },
  })

  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(e) => {
        e.preventDefault()
        void form.handleSubmit()
      }}
    >
      {save.error && <ErrorAlert error={save.error} />}

      <form.Field name="owner_names">
        {(field) => (
          <Field>
            <FieldLabel htmlFor="triage-owner-names">Owner names (regex, one per line)</FieldLabel>
            <Textarea
              id="triage-owner-names"
              rows={2}
              value={field.state.value}
              onBlur={field.handleBlur}
              onChange={(e) => field.handleChange(e.target.value)}
              placeholder="e.g. anh Dat"
            />
            <FieldDescription>
              Group messages matching any pattern are ranked with direct asks.
            </FieldDescription>
            <FieldError errors={field.state.meta.errors} />
          </Field>
        )}
      </form.Field>

      <form.Field name="no_reply">
        {(field) => (
          <Field>
            <FieldLabel htmlFor="triage-no-reply">
              No-reply senders (regex, one per line)
            </FieldLabel>
            <Textarea
              id="triage-no-reply"
              rows={3}
              value={field.state.value}
              onBlur={field.handleBlur}
              onChange={(e) => field.handleChange(e.target.value)}
            />
            <FieldError errors={field.state.meta.errors} />
          </Field>
        )}
      </form.Field>

      <div className="grid gap-4 sm:grid-cols-2">
        <form.Field name="gmail_query">
          {(field) => (
            <Field>
              <FieldLabel htmlFor="triage-gmail-query">Gmail query</FieldLabel>
              <Input
                id="triage-gmail-query"
                value={field.state.value}
                onBlur={field.handleBlur}
                onChange={(e) => field.handleChange(e.target.value)}
              />
              <FieldError errors={field.state.meta.errors} />
            </Field>
          )}
        </form.Field>

        <form.Field name="per_run">
          {(field) => (
            <Field>
              <FieldLabel htmlFor="triage-per-run">Conversations per run</FieldLabel>
              <Input
                id="triage-per-run"
                type="number"
                min={1}
                max={100}
                value={field.state.value}
                onBlur={field.handleBlur}
                onChange={(e) => field.handleChange(Number(e.target.value))}
              />
              <FieldError errors={field.state.meta.errors} />
            </Field>
          )}
        </form.Field>
      </div>

      <div className="flex flex-col gap-3">
        <form.Field name="drop_lark_apps">
          {(field) => (
            <div className="flex items-center justify-between gap-3">
              <div className="min-w-0">
                <FieldLabel htmlFor="triage-drop-lark-apps">Skip Lark app messages</FieldLabel>
                <FieldDescription>
                  Ignore messages sent by Lark apps/bots outside bot chats.
                </FieldDescription>
              </div>
              <Switch
                id="triage-drop-lark-apps"
                checked={field.state.value}
                onCheckedChange={(v) => field.handleChange(Boolean(v))}
              />
            </div>
          )}
        </form.Field>

        <form.Field name="triage_decisions">
          {(field) => (
            <div className="flex items-center justify-between gap-3">
              <div className="min-w-0">
                <FieldLabel htmlFor="triage-decisions">Decision model pre-filter</FieldLabel>
                <FieldDescription>
                  Ask the decision model before waking the Bot and set aside conversations marked
                  skip. Off by default.
                </FieldDescription>
              </div>
              <Switch
                id="triage-decisions"
                checked={field.state.value}
                onCheckedChange={(v) => field.handleChange(Boolean(v))}
              />
            </div>
          )}
        </form.Field>
      </div>

      <Collapsible open={advancedOpen} onOpenChange={setAdvancedOpen}>
        <CollapsibleTrigger
          render={
            <Button type="button" variant="ghost" size="sm">
              <ChevronDown
                className={
                  advancedOpen
                    ? "size-4 rotate-180 transition-transform"
                    : "size-4 transition-transform"
                }
                aria-hidden
              />
              Advanced limits
            </Button>
          }
        />
        <CollapsibleContent>
          <div className="mt-3 flex flex-col gap-4">
            <form.Field name="list_headers">
              {(field) => (
                <Field>
                  <FieldLabel htmlFor="triage-list-headers">
                    Gmail list headers (one per line)
                  </FieldLabel>
                  <Textarea
                    id="triage-list-headers"
                    rows={2}
                    value={field.state.value}
                    onBlur={field.handleBlur}
                    onChange={(e) => field.handleChange(e.target.value)}
                  />
                  <FieldError errors={field.state.meta.errors} />
                </Field>
              )}
            </form.Field>

            <div className="grid gap-4 sm:grid-cols-2">
              {(
                [
                  ["first_look_back_minutes", "First look-back (minutes)", 1, 10080],
                  ["per_source", "Max mails per run", 1, 5000],
                  ["scan_messages", "Max chat messages scanned", 1, 50000],
                  ["print_bytes", "Max pre-check output bytes", 1000, 16000],
                  ["lark_chats", "Max Lark chats per run", 1, 5000],
                  ["lark_messages", "Max Lark messages per run", 1, 50000],
                  ["lark_idle_stop", "Lark idle-stop chats", 1, 500],
                  ["lark_search_pages", "Lark search pages cap", 1, 200],
                ] as const
              ).map(([name, label, min, max]) => (
                <form.Field key={name} name={name}>
                  {(field) => (
                    <Field>
                      <FieldLabel htmlFor={`triage-${name}`}>{label}</FieldLabel>
                      <Input
                        id={`triage-${name}`}
                        type="number"
                        min={min}
                        max={max}
                        value={field.state.value}
                        onBlur={field.handleBlur}
                        onChange={(e) => field.handleChange(Number(e.target.value))}
                      />
                      <FieldError errors={field.state.meta.errors} />
                    </Field>
                  )}
                </form.Field>
              ))}
            </div>
          </div>
        </CollapsibleContent>
      </Collapsible>

      <div className="flex justify-end">
        <Button type="submit" disabled={save.isPending}>
          {save.isPending ? "Saving…" : "Save filters"}
        </Button>
      </div>
    </form>
  )
}
