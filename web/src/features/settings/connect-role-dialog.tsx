import { useForm } from "@tanstack/react-form"
import { useMutation } from "@tanstack/react-query"
import { Copy } from "lucide-react"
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

// RoleName is a role as the AWS console lists it: its name, with the whole ARN on hover and a button that copies
// it (the console shows a role's name in its list and its ARN, with a copy button, on the role's own page).
export function RoleName({ arn }: { arn: string }) {
  const name = arn.slice(arn.lastIndexOf("/") + 1)

  async function copy() {
    try {
      await navigator.clipboard.writeText(arn)
      said("Role ARN copied")
    } catch {
      // No clipboard (an insecure page): the ARN is still in the title.
    }
  }

  return (
    <span className="inline-flex min-w-0 items-center gap-1">
      <span className="truncate" title={arn}>{`Role ${name}`}</span>
      <Button
        variant="ghost"
        size="icon-xs"
        aria-label="Copy the role's ARN"
        onClick={() => void copy()}
      >
        <Copy />
      </Button>
    </span>
  )
}

const roleSchema = z.object({
  label: labelSchema,
  roleArn: z
    .string()
    .trim()
    .regex(
      /^arn:aws(-cn|-us-gov)?:iam::\d{12}:role\/\S+$/,
      "A role's ARN, such as arn:aws:iam::123456789012:role/hypomnema/hypomnema-read.",
    ),
  key: labelSchema,
  accessKeyId: z.string().trim(),
  secretAccessKey: z.string().trim(),
})

// ConnectRoleDialog connects a role of an AWS account (issue #331): its ARN and the name of the key that assumes it,
// with the key itself the first time that name is used or to replace it. The control plane assumes the role once,
// which shows the key and the role's trust work, and keeps the key in the vault; a refused assume keeps nothing and
// is shown here. The fields are the AWS CLI's for a role profile (role_arn, source_profile) and for a key.
export function ConnectRoleDialog({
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
  const keys = [...new Set(service.connections.map((c) => c.key).filter(Boolean))]

  const connect = useMutation({
    mutationFn: (value: z.infer<typeof roleSchema>) =>
      putIntegrationConnection({
        path: { integration: service.id, label: value.label },
        body: {
          role_arn: value.roleArn.trim(),
          key: value.key,
          ...(value.accessKeyId.trim() !== "" && {
            access_key_id: value.accessKeyId.trim(),
            secret_access_key: value.secretAccessKey.trim(),
          }),
          ...(chats !== undefined && { chats }),
        },
      }),
  })

  const form = useForm({
    defaultValues: {
      label: connection?.label ?? "",
      roleArn: connection?.role_arn ?? "",
      key: connection?.key ?? keys[0] ?? "main",
      accessKeyId: "",
      secretAccessKey: "",
    },
    validators: { onSubmit: roleSchema },
    onSubmit: async ({ value }) => {
      try {
        await connect.mutateAsync(value)
      } catch {
        return // The dialog stays open and shows what the server refused.
      }

      await refresh()
      change(false)
      said(`${service.name} role ${value.label} is connected`)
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
            {connection ? `Connect ${connection.label} again` : `Add an ${service.name} role`}
          </DialogTitle>
          <DialogDescription>
            Agents you give this role act in your AWS account with the rights its policies allow.
            Hypomnema assumes it with a key that may only assume roles; the key is kept encrypted in
            the vault and is not shown again.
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
                      placeholder="main-read"
                      description="What you call this role here, such as main-read."
                    />
                  )}
                </form.Field>
              )}
              <form.Field name="roleArn">
                {(field) => (
                  <TextField
                    field={field}
                    label="Role ARN"
                    placeholder="arn:aws:iam::123456789012:role/hypomnema/hypomnema-read"
                  />
                )}
              </form.Field>
              <form.Field name="key">
                {(field) => (
                  <TextField
                    field={field}
                    label="Key"
                    description={
                      keys.length > 0
                        ? `The name of the key that assumes it. Kept: ${keys.join(", ")}.`
                        : "The name the key that assumes it is kept under, such as main."
                    }
                  />
                )}
              </form.Field>
              <form.Field name="accessKeyId">
                {(field) => (
                  <TextField
                    field={field}
                    label="Access key ID"
                    description="Only for a key not kept yet, or to replace it."
                  />
                )}
              </form.Field>
              <form.Field name="secretAccessKey">
                {(field) => <TextField field={field} label="Secret access key" secret />}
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
