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

const accountSchema = z.object({
  label: labelSchema,
  address: z
    .string()
    .trim()
    .regex(/^https?:\/\/[^\s/?#]+[^\s?#]*$/i, "An address such as https://superset.example.com."),
  username: z.string().trim().min(1, "Give the account's user name."),
  password: z.string().min(1, "Give the account's password."),
})

// ConnectAccountDialog connects a service that is an account at an address of its own (Superset): the address,
// a user name and a password. The control plane signs in there once, which shows that they work, and keeps the
// password in the vault; a refused sign-in keeps nothing and is shown here. For an account that exists the name
// is fixed and the address and user name start as they are; the password is typed again, as it is never shown.
// The arrangement is the Lark dialog's, with the fields both Superset MCP servers ask for.
export function ConnectAccountDialog({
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
  const [chats, setChats] = useState<boolean>()

  const connect = useMutation({
    mutationFn: (value: z.infer<typeof accountSchema>) =>
      putIntegrationConnection({
        path: { integration: service.id, label: value.label },
        body: {
          address: value.address.trim(),
          username: value.username.trim(),
          password: value.password,
          ...(chats !== undefined && { chats }),
        },
      }),
  })

  const form = useForm({
    defaultValues: {
      label: connection?.label ?? "",
      address: connection?.address ?? "",
      username: connection?.account ?? "",
      password: "",
    },
    validators: { onSubmit: accountSchema },
    onSubmit: async ({ value }) => {
      try {
        await connect.mutateAsync(value)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
      said(`${service.name} account ${value.label} is connected`)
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
            {connection ? `Connect ${connection.label} again` : `Add a ${service.name} account`}
          </DialogTitle>
          <DialogDescription>
            {`Hypomnema signs in to your ${service.name} with this account and reads what the account may read there. The password is kept encrypted in the vault and is not shown again.`}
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
                      description="What you call this account here, such as work."
                    />
                  )}
                </form.Field>
              )}
              <form.Field name="address">
                {(field) => (
                  <TextField
                    field={field}
                    label="Address"
                    placeholder="https://superset.example.com"
                    description={`Where your ${service.name} is, as you open it in a browser.`}
                  />
                )}
              </form.Field>
              <form.Field name="username">
                {(field) => (
                  <TextField
                    field={field}
                    label="User name"
                    description={`An account of ${service.name}'s own, not one that signs in through another service.`}
                  />
                )}
              </form.Field>
              <form.Field name="password">
                {(field) => <TextField field={field} label="Password" secret />}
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
