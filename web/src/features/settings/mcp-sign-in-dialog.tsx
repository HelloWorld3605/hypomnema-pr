import { useEffect, useId, useRef, useState, type FormEvent, type ReactElement } from "react"
import { ExternalLink } from "lucide-react"

import { beginIntegrationSignIn, completeIntegrationSignIn } from "@/api/generated/sdk.gen"
import type { Integration, IntegrationConnection, SignIn } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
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
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import { useRefreshConnectionActions, useRefreshServices } from "./use-integrations"

export function McpSignInDialog({
  service,
  connection,
  trigger,
}: {
  service: Integration
  connection: IntegrationConnection
  trigger?: ReactElement
}) {
  const [open, setOpen] = useState(false)

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      {trigger ? (
        <DialogTrigger render={trigger} />
      ) : (
        <DialogTrigger
          render={
            <Button size="sm" variant={connection.sign_in_required ? "default" : "outline"} />
          }
        >
          {connection.sign_in_required ? "Sign in" : "Sign in again"}
        </DialogTrigger>
      )}
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Sign in to {connection.label}</DialogTitle>
          <DialogDescription>
            The authorization page opens in a new tab. Return here when it finishes.
          </DialogDescription>
        </DialogHeader>
        {open && (
          <McpSignInForm
            integration={service.id}
            label={connection.label}
            onDone={() => setOpen(false)}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}

function McpSignInForm({
  integration,
  label,
  onDone,
}: {
  integration: string
  label: string
  onDone: () => void
}) {
  const formId = useId()
  const refresh = useRefreshServices()
  const refreshActions = useRefreshConnectionActions()
  const request = useRef<AbortController | null>(null)
  const [started, setStarted] = useState<SignIn>()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()

  useEffect(() => () => request.current?.abort(), [])

  async function start(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (request.current) return
    const data = new FormData(event.currentTarget)
    const id = String(data.get("client-id")).trim()
    const secret = String(data.get("client-secret"))
    if (secret && !id) {
      setError(new Error("Enter the client ID with its secret."))
      return
    }

    const controller = new AbortController()
    request.current = controller
    setPending(true)
    setError(undefined)
    try {
      const { data: signIn } = await beginIntegrationSignIn({
        path: { integration },
        body: { label, client_id: id || undefined, client_secret: secret || undefined },
        signal: controller.signal,
      })
      if (!controller.signal.aborted) setStarted(signIn)
    } catch (cause) {
      if (!controller.signal.aborted) setError(cause)
    } finally {
      request.current = null
      if (!controller.signal.aborted) setPending(false)
    }
  }

  async function complete(signIn: SignIn) {
    if (request.current) return
    const controller = new AbortController()
    request.current = controller
    setPending(true)
    setError(undefined)
    try {
      await completeIntegrationSignIn({
        path: { integration, sign_in_id: signIn.id },
        body: {},
        signal: controller.signal,
      })
      await Promise.all([refresh(), refreshActions(integration, label)])
      if (!controller.signal.aborted) {
        onDone()
        said(`Signed in to ${label}`)
      }
    } catch (cause) {
      if (!controller.signal.aborted) {
        setStarted(undefined)
        setError(cause)
      }
    } finally {
      request.current = null
      if (!controller.signal.aborted) setPending(false)
    }
  }

  return (
    <>
      <DialogPanel>
        {started ? (
          <div className="flex flex-col items-start gap-2">
            <a
              href={started.url}
              target="_blank"
              rel="noreferrer"
              className={buttonVariants({ variant: "outline" })}
              onClick={() => void complete(started)}
            >
              <ExternalLink data-icon="inline-start" />
              Open sign-in page
            </a>
            {pending && (
              <output className="flex items-center gap-2 text-muted-foreground">
                <Spinner />
                Waiting for sign-in…
              </output>
            )}
          </div>
        ) : (
          <form id={formId} onSubmit={(event) => void start(event)} autoComplete="off">
            <FieldGroup>
              <Field>
                <FieldLabel htmlFor={`${formId}-client`}>Client ID</FieldLabel>
                <Input
                  id={`${formId}-client`}
                  name="client-id"
                  maxLength={1024}
                  aria-describedby={`${formId}-client-help`}
                />
                <FieldDescription id={`${formId}-client-help`}>
                  Optional. Leave blank to use the configured OAuth client.
                </FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor={`${formId}-secret`}>Client secret</FieldLabel>
                <Input
                  id={`${formId}-secret`}
                  name="client-secret"
                  type="password"
                  autoComplete="new-password"
                  maxLength={1024}
                />
              </Field>
            </FieldGroup>
          </form>
        )}
        <ErrorAlert error={error} />
      </DialogPanel>
      <DialogFooter>
        <DialogClose render={<Button variant="outline" />}>
          {started ? "Close" : "Cancel"}
        </DialogClose>
        {!started && (
          <Button type="submit" form={formId} disabled={pending}>
            {pending && <Spinner data-icon="inline-start" />}
            Continue
          </Button>
        )}
      </DialogFooter>
    </>
  )
}
