import { useForm } from "@tanstack/react-form"
import { useMutation } from "@tanstack/react-query"
import { Copy, ExternalLink } from "lucide-react"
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
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import { keptChats, labelSchema } from "./service-meta"
import { UseInChatsField } from "./use-in-chats-field"
import { useRefreshServices } from "./use-integrations"

const userSchema = z.object({
  label: labelSchema,
  app: z.string().min(1, "Choose the app to sign in through."),
})

// UserSignInDialog signs the owner in to an app service (Lark) as himself, through one of the apps he connected
// (issue #468), as lark-cli's `auth login` does by device code (cmd/auth/login.go): he names the account and the
// app and is given a link and a code, which he enters on any device, the phone he is signed in on at Lark first.
// The dialog waits for it meanwhile, as `integrations connect lark --as-user` does. Its steps are SignInDialog's.
// For an account that exists the name is fixed and its app starts as it is.
export function UserSignInDialog({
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
  const apps = service.connections.filter((c) => !c.app)

  const begin = useMutation({
    mutationFn: async (value: z.infer<typeof userSchema>) =>
      (
        await beginIntegrationSignIn({
          path: { integration: service.id },
          body: { label: value.label, app: value.app, ...(chats !== undefined && { chats }) },
        })
      ).data,
  })

  const complete = useMutation({
    mutationFn: (id: string) =>
      completeIntegrationSignIn({ path: { integration: service.id, sign_in_id: id }, body: {} }),
  })

  const form = useForm({
    defaultValues: {
      label: connection?.label ?? "me",
      app: connection?.app ?? apps[0]?.label ?? "",
    },
    validators: { onSubmit: userSchema },
    onSubmit: async ({ value }) => {
      let signIn: SignIn
      try {
        signIn = await begin.mutateAsync(value)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      setStarted(signIn)

      try {
        await complete.mutateAsync(signIn.id)
      } catch {
        return // The dialog shows why, and the owner starts again.
      }

      await refresh()
      change(false)
      said(`${service.name} account ${value.label} is connected as you`)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      setStarted(null)
      setChats(undefined)
      form.reset()
      begin.reset()
      complete.reset()
    }
  }

  function again() {
    setStarted(null)
    begin.reset()
    complete.reset()
  }

  async function copy(code: string) {
    try {
      await navigator.clipboard.writeText(code)
      said("Code copied")
    } catch {
      // No clipboard (an insecure page): the code is on the screen to type.
    }
  }

  const appNames = Object.fromEntries(apps.map((a) => [a.label, `${a.label} (${a.account})`]))
  const waiting = started !== null && complete.isPending

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {connection
              ? `Sign ${connection.label} in again`
              : `Sign in to ${service.name} as yourself`}
          </DialogTitle>
          <DialogDescription>
            {started
              ? `Open the link on any device where you are signed in to ${service.name}, and enter the code there.`
              : `A Bot given it then reads what you can read in ${service.name}, only when you ask it yourself. Anything it would send or change as you waits for your yes. Your password never passes through here.`}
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
              void form.handleSubmit()
            }}
          >
            {!started && (
              <FieldGroup>
                {!connection && (
                  <form.Field name="label">
                    {(field) => (
                      <TextField
                        field={field}
                        label="Name"
                        placeholder="me"
                        description="What you call your own account here, such as me."
                      />
                    )}
                  </form.Field>
                )}
                <form.Field name="app">
                  {(field) => (
                    <Field>
                      <FieldLabel htmlFor={`${formId}-app`}>App</FieldLabel>
                      <Select
                        value={field.state.value}
                        onValueChange={(next) => next && field.handleChange(next)}
                        items={appNames}
                      >
                        <SelectTrigger id={`${formId}-app`}>
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {apps.map((a) => (
                            <SelectItem key={a.label} value={a.label}>
                              {appNames[a.label]}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <FieldDescription>
                        {`The app needs "Refresh user_access_token" on in its security settings at ${service.name}.`}
                      </FieldDescription>
                    </Field>
                  )}
                </form.Field>
                <form.Subscribe selector={(state) => state.values.label}>
                  {(label) => (
                    <UseInChatsField
                      id={`${formId}-chats`}
                      own
                      on={chats ?? keptChats(service, label) ?? true}
                      onChange={setChats}
                    />
                  )}
                </form.Subscribe>
              </FieldGroup>
            )}
            {started && (
              <FieldGroup>
                <Field>
                  <FieldLabel>Code</FieldLabel>
                  <span className="flex items-center gap-2">
                    <span className="font-mono text-2xl font-semibold tracking-widest">
                      {started.user_code}
                    </span>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label="Copy the code"
                      onClick={() => void copy(started.user_code ?? "")}
                    >
                      <Copy />
                    </Button>
                  </span>
                </Field>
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
                {waiting && (
                  <output className="flex items-center gap-2 text-sm text-muted-foreground">
                    <Spinner />
                    {`Waiting for the code, for ${Math.max(1, Math.round(started.expires_in_seconds / 60))} minutes`}
                  </output>
                )}
              </FieldGroup>
            )}
            <ErrorAlert error={begin.error ?? complete.error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          {started && complete.isError ? (
            <Button onClick={again}>Start again</Button>
          ) : (
            !started && (
              <Button
                type="submit"
                form={formId}
                focusableWhenDisabled={begin.isPending}
                disabled={begin.isPending}
              >
                {begin.isPending && <Spinner data-icon="inline-start" />}
                Continue
              </Button>
            )
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
