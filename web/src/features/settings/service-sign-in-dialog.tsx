import { useForm } from "@tanstack/react-form"
import { useMutation } from "@tanstack/react-query"
import { ExternalLink } from "lucide-react"
import { useId, useState, type ReactElement } from "react"
import { z } from "zod"

import "@/api/client"
import { beginIntegrationSignIn, completeIntegrationSignIn } from "@/api/generated/sdk.gen"
import type { Integration, IntegrationConnection, SignIn } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { Button, buttonVariants } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import { ServiceMark } from "./service-mark"
import { about, keptChats, labelSchema, serviceName } from "./service-meta"
import { UseInChatsField } from "./use-in-chats-field"
import { useRefreshServices } from "./use-integrations"

// What a service is asked for: nothing, to read, or to read and write.
const modes = ["write", "read", "none"] as const

type Mode = (typeof modes)[number]

const modeNames: Record<Mode, string> = {
  write: "Read and write",
  read: "Read only",
  none: "Not connected",
}

const startSchema = z.object({
  label: labelSchema,
  access: z
    .record(z.string(), z.enum(modes))
    .refine((access) => Object.values(access).some((m) => m !== "none"), "Choose a service."),
})

const finishSchema = z.object({
  callback: z
    .string()
    .trim()
    .refine((typed) => typed.includes("code="), "Paste the whole address the browser ended on."),
})

// SignInDialog signs an account in, in two steps, as Hermes' google-workspace skill does with two commands
// (scripts/setup.py: --auth-url, then --auth-code): the owner names the account and what it may do and gets a
// link; he signs in on that page, which ends on an address that does not load, and pastes that address here. For
// an account that exists the label is fixed and its services start as they are.
export function SignInDialog({
  service,
  connection,
  trigger,
}: {
  service: Integration
  connection?: IntegrationConnection
  trigger: ReactElement
}) {
  const formId = useId()
  const refresh = useRefreshServices()
  const [open, setOpen] = useState(false)
  const [started, setStarted] = useState<SignIn | null>(null)
  const [chats, setChats] = useState<boolean>()

  const granted = (id: string): Mode => {
    if (!connection) return "write"
    if (connection.services.includes(id)) return "write"

    return connection.services.includes(`${id}:read`) ? "read" : "none"
  }

  const begin = useMutation({
    mutationFn: async (value: z.infer<typeof startSchema>) =>
      (
        await beginIntegrationSignIn({
          path: { integration: service.id },
          body: {
            label: value.label,
            services: service.services
              .filter((id) => value.access[id] !== "none")
              .map((id) => (value.access[id] === "read" ? `${id}:read` : id)),
            ...(chats !== undefined && { chats }),
          },
        })
      ).data,
  })

  const complete = useMutation({
    mutationFn: (callback: string) =>
      completeIntegrationSignIn({
        path: { integration: service.id, sign_in_id: started?.id ?? "" },
        body: { callback: callback.trim() },
      }),
  })

  const start = useForm({
    defaultValues: {
      label: connection?.label ?? "",
      access: Object.fromEntries(service.services.map((id) => [id, granted(id)])) as Record<
        string,
        Mode
      >,
    },
    validators: { onSubmit: startSchema },
    onSubmit: async ({ value }) => {
      try {
        setStarted(await begin.mutateAsync(value))
      } catch {
        // The dialog stays open and shows what the server refused.
      }
    },
  })

  const finish = useForm({
    defaultValues: { callback: "" },
    validators: { onSubmit: finishSchema },
    onSubmit: async ({ value }) => {
      try {
        await complete.mutateAsync(value.callback)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
      said(`${service.name} account ${start.state.values.label} is connected`)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      setStarted(null)
      setChats(undefined)
      start.reset()
      finish.reset()
      begin.reset()
      complete.reset()
    }
  }

  const pending = begin.isPending || complete.isPending

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent size="lg">
        <DialogHeader>
          <DialogTitle>
            {connection ? `Sign ${connection.label} in again` : `Add a ${service.name} account`}
          </DialogTitle>
          <DialogDescription>
            {started
              ? `Sign in on ${service.name}'s page. The browser then ends on an address that does not load: copy that whole address and paste it here.`
              : `Name the account and choose what Hypomnema may do with it. You then sign in on ${service.name}'s own page; your password never passes through here.`}
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <form
            id={formId}
            autoComplete="off"
            noValidate
            className="flex flex-col gap-4"
            onSubmit={(event) => {
              event.preventDefault()
              void (started ? finish.handleSubmit() : start.handleSubmit())
            }}
          >
            {!started && (
              <FieldGroup>
                {!connection && (
                  <start.Field name="label">
                    {(field) => (
                      <TextField
                        field={field}
                        label="Name"
                        placeholder="work"
                        description="What you call this account, such as work or personal."
                      />
                    )}
                  </start.Field>
                )}
                <FieldSet>
                  <FieldLegend variant="label">Access</FieldLegend>
                  <start.Field name="access">
                    {(field) => (
                      <FieldGroup>
                        {service.services.map((id) => (
                          <Field key={id} orientation="horizontal">
                            <ServiceMark id={id} />
                            <FieldContent>
                              <FieldLabel htmlFor={`access-${id}`}>{serviceName(id)}</FieldLabel>
                              <FieldDescription>{about[id]?.holds}</FieldDescription>
                            </FieldContent>
                            <Select
                              value={field.state.value[id] ?? "none"}
                              onValueChange={(mode) =>
                                mode &&
                                field.handleChange({
                                  ...field.state.value,
                                  [id]: mode,
                                })
                              }
                              items={modeNames}
                            >
                              <SelectTrigger id={`access-${id}`} size="sm">
                                <SelectValue />
                              </SelectTrigger>
                              <SelectContent>
                                <SelectItem value="write">{modeNames.write}</SelectItem>
                                <SelectItem value="read">{modeNames.read}</SelectItem>
                                <SelectItem value="none">{modeNames.none}</SelectItem>
                              </SelectContent>
                            </Select>
                          </Field>
                        ))}
                        {!field.state.meta.isValid && (
                          <p role="alert" className="text-sm text-destructive">
                            Choose at least one service.
                          </p>
                        )}
                      </FieldGroup>
                    )}
                  </start.Field>
                </FieldSet>
                <start.Subscribe selector={(state) => state.values.label}>
                  {(label) => (
                    <UseInChatsField
                      id={`${formId}-chats`}
                      on={chats ?? keptChats(service, label) ?? false}
                      onChange={setChats}
                    />
                  )}
                </start.Subscribe>
              </FieldGroup>
            )}
            {started && (
              <FieldGroup>
                {/* A link that looks like a button: it leaves this page, so it is an anchor, not a button. */}
                <a
                  href={started.url}
                  target="_blank"
                  rel="noreferrer"
                  className={buttonVariants({ variant: "outline" })}
                >
                  <ExternalLink data-icon="inline-start" />
                  Open {service.name}&apos;s sign-in page
                </a>
                <finish.Field name="callback">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Address the browser ended on"
                      placeholder="http://localhost:1/?state=…&code=…"
                      description={`Within ${Math.round(started.expires_in_seconds / 60)} minutes.`}
                    />
                  )}
                </finish.Field>
              </FieldGroup>
            )}
            <ErrorAlert error={begin.error ?? complete.error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button type="submit" form={formId} disabled={pending}>
            {pending && <Spinner data-icon="inline-start" />}
            {started ? "Connect" : "Continue"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
