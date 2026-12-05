import { useForm } from "@tanstack/react-form"
import { useMutation } from "@tanstack/react-query"
import { useId, useState, type ReactElement } from "react"
import { z } from "zod"

import "@/api/client"
import { putIntegrationConnection } from "@/api/generated/sdk.gen"
import type { Integration, IntegrationConnection } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { Button } from "@/components/ui/button"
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
import { FieldGroup } from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import { keptChats, labelSchema } from "./service-meta"
import { UseInChatsField } from "./use-in-chats-field"
import { useRefreshServices } from "./use-integrations"

const appSchema = z.object({
  label: labelSchema,
  appId: z.string().trim().min(1, "The app's App ID, such as cli_…"),
  appSecret: z.string().trim().min(1, "The app's App Secret."),
})

// ConnectAppDialog adds an app of a service that is one (Lark): each account is an app of its own (issue #311,
// as each of OpenClaw's Feishu accounts has its own appId and appSecret). There is nothing to sign in to: the owner
// names the account and gives the app's App ID and App Secret, with the fields the Channels page's setup dialog
// asks them with (channels-screen.tsx, SetUpDialog), and the control plane checks them with the service and reads
// the app's name. For an account that exists the name is fixed and the App ID starts as it is; the secret is typed
// again, as it is never shown.
export function ConnectAppDialog({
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
  // The owner's choice of "Use in chats"; undefined until he moves the switch, and then nothing is sent.
  const [chats, setChats] = useState<boolean>()

  const connect = useMutation({
    mutationFn: (value: z.infer<typeof appSchema>) =>
      putIntegrationConnection({
        path: { integration: service.id, label: value.label },
        body: {
          app_id: value.appId.trim(),
          app_secret: value.appSecret.trim(),
          ...(chats !== undefined && { chats }),
        },
      }),
  })

  const form = useForm({
    defaultValues: {
      label: connection?.label ?? "",
      appId: connection?.app_id ?? "",
      appSecret: "",
    },
    validators: { onSubmit: appSchema },
    onSubmit: async ({ value }) => {
      try {
        await connect.mutateAsync(value)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
      said(`${service.name} app ${value.label} is connected`)
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (!next) {
      setChats(undefined)
      form.reset()
      connect.reset()
    }
  }

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger render={trigger} />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {connection ? `Change the app of ${connection.label}` : `Add a ${service.name} app`}
          </DialogTitle>
          <DialogDescription>
            {`The App ID and App Secret are on the app's Credentials page in ${service.name}'s developer console. Hypomnema checks them with ${service.name} and then works as the app, with what the app is allowed there. The secret goes to the vault and is not shown again.`}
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
            <FieldGroup>
              {!connection && (
                <form.Field name="label">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Name"
                      placeholder="work"
                      description="What you call this app here, such as work or report."
                    />
                  )}
                </form.Field>
              )}
              <form.Field name="appId">
                {(field) => <TextField field={field} label="App ID" placeholder="cli_…" />}
              </form.Field>
              <form.Field name="appSecret">
                {(field) => <TextField field={field} label="App Secret" secret />}
              </form.Field>
              <form.Subscribe selector={(state) => state.values.label}>
                {(label) => (
                  <UseInChatsField
                    id={`${formId}-chats`}
                    on={chats ?? keptChats(service, label) ?? false}
                    onChange={setChats}
                  />
                )}
              </form.Subscribe>
            </FieldGroup>
            <ErrorAlert error={connect.error} />
          </form>
        </DialogPanel>
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button
            type="submit"
            form={formId}
            focusableWhenDisabled={connect.isPending}
            disabled={connect.isPending}
          >
            {connect.isPending && <Spinner data-icon="inline-start" />}
            Connect
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
