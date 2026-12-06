import { useForm } from "@tanstack/react-form"
import { useMutation } from "@tanstack/react-query"
import { KeyRound } from "lucide-react"
import { useEffect, useId, useState, type ComponentProps, type ReactElement } from "react"
import { z } from "zod"

import "@/api/client"
import { putSecret } from "@/api/generated/sdk.gen"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { Button } from "@/components/ui/button"
import { FieldGroup } from "@/components/ui/field"
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { toast } from "@/components/ui/toast"
import { useRefreshSecrets } from "@/features/settings/use-secrets"
import { said } from "@/lib/said"

const secretSchema = z.object({
  name: z
    .string()
    .trim()
    .regex(/^[a-z0-9][a-z0-9-]{0,62}$/, "Lower-case letters, digits and dashes, 63 at most."),
  value: z.string().min(1, "A value is required."),
})

// InlineSecretSheet lets the owner save a missing or new Vault secret right from a live chat without navigating to
// /settings/vault (issue #2207).
//
// From: .tmp/orca/mobile/src/mcp-servers/MobileMcpSecretSheet.tsx:1-120 (inline masked secret recovery sheet saving
// straight to the backend vault, never persisted to browser storage).
export function InlineSecretSheet({
  open: controlledOpen,
  onOpenChange,
  defaultName = "",
  trigger,
  onSaved,
  finalFocus,
}: {
  open?: boolean
  onOpenChange?: (open: boolean) => void
  defaultName?: string
  trigger?: ReactElement
  onSaved?: (name: string) => void
  finalFocus?: ComponentProps<typeof SheetContent>["finalFocus"]
}) {
  const formId = useId()
  const refreshSecrets = useRefreshSecrets()
  const [uncontrolledOpen, setUncontrolledOpen] = useState(false)
  const open = controlledOpen ?? uncontrolledOpen

  const save = useMutation({
    mutationFn: ({ name, value }: { name: string; value: string }) =>
      putSecret({ path: { name }, body: { value } }),
  })

  const form = useForm({
    defaultValues: { name: defaultName, value: "" },
    validators: { onSubmit: secretSchema },
    onSubmit: async ({ value }) => {
      const name = value.name.trim()
      try {
        await save.mutateAsync({ name, value: value.value })
      } catch {
        return
      }

      await refreshSecrets()
      setOpen(false)
      toast.add({ title: `Saved ${name} to Vault`, type: "success" })
      said(`${name} was saved to Vault`)
      onSaved?.(name)
    },
  })

  function setOpen(next: boolean) {
    if (controlledOpen === undefined) setUncontrolledOpen(next)
    onOpenChange?.(next)
    if (!next) {
      form.reset({ name: defaultName, value: "" })
      save.reset()
    }
  }

  useEffect(() => {
    if (open) {
      form.reset({ name: defaultName, value: "" })
      save.reset()
    }
    // Reset fields whenever the sheet opens or the prefilled name changes.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, defaultName])

  return (
    <Sheet open={open} onOpenChange={setOpen}>
      {trigger && <SheetTrigger render={trigger} />}
      <SheetContent side="right" size="lg" finalFocus={finalFocus}>
        <SheetHeader>
          <SheetTitle>
            <span className="inline-flex items-center gap-2">
              <KeyRound className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
              Add secret to Vault
            </span>
          </SheetTitle>
          <SheetDescription>
            Save a credential encrypted on the server without leaving this chat. Secret values are
            never stored in browser storage.
          </SheetDescription>
        </SheetHeader>

        <form
          id={formId}
          autoComplete="off"
          noValidate
          className="flex flex-1 flex-col gap-4 overflow-y-auto px-4"
          onSubmit={(event) => {
            event.preventDefault()
            void form.handleSubmit()
          }}
        >
          <FieldGroup>
            <form.Field name="name">
              {(field) => (
                <TextField
                  field={field}
                  label="Secret name"
                  placeholder="openai-key"
                  description="Lower-case letters, digits and dashes."
                />
              )}
            </form.Field>
            <form.Field name="value">
              {(field) => (
                <TextField
                  field={field}
                  label="Secret value"
                  secret
                  placeholder="••••••••"
                  description="Masked while typing; never kept in localStorage or sessionStorage."
                />
              )}
            </form.Field>
          </FieldGroup>
          <ErrorAlert error={save.error} />
        </form>

        <SheetFooter>
          <div className="flex flex-col-reverse gap-2 sm:flex-row sm:justify-end">
            <SheetClose render={<Button type="button" variant="outline" />}>Cancel</SheetClose>
            <Button
              type="submit"
              form={formId}
              focusableWhenDisabled={save.isPending}
              disabled={save.isPending}
            >
              {save.isPending && <Spinner data-icon="inline-start" />}
              Save to Vault
            </Button>
          </div>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}
