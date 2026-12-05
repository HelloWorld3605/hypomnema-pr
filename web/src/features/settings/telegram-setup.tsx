import { useForm } from "@tanstack/react-form"
import { useId, useState, type ReactElement } from "react"
import { z } from "zod"

import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { Button } from "@/components/ui/button"
import {
  DialogClose,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogTitle,
} from "@/components/ui/dialog"
import { FieldGroup } from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"

const telegramClientSchema = z.object({
  api_id: z
    .string()
    .trim()
    .regex(/^[0-9]+$/, "Enter the numeric api_id.")
    .refine(
      (id) => Number(id) > 0 && Number(id) <= 2147483647,
      "Enter a positive Telegram api_id.",
    ),
  api_hash: z
    .string()
    .trim()
    .regex(/^[a-f0-9]{32}$/i, "Enter the 32-character hexadecimal api_hash."),
})

export function TelegramSetup({
  replacing,
  save,
  chats,
}: {
  replacing: boolean
  save: (id: string, hash: string) => Promise<void>
  // chats is the "Use in chats" switch of the account the save links at once; none when it links nothing.
  chats?: ReactElement
}) {
  const formId = useId()
  const [error, setError] = useState<unknown>(null)
  const form = useForm({
    defaultValues: { api_id: "", api_hash: "" },
    validators: { onSubmit: telegramClientSchema },
    onSubmit: async ({ value }) => {
      setError(null)
      try {
        await save(value.api_id, value.api_hash)
      } catch (error) {
        setError(error)
      }
    },
  })

  return (
    <>
      <DialogHeader>
        <DialogTitle>{replacing ? "Replace Telegram credentials" : "Set up Telegram"}</DialogTitle>
        <DialogDescription>
          Sign in at{" "}
          <a
            href="https://my.telegram.org/apps"
            target="_blank"
            rel="noreferrer"
            className="text-foreground underline underline-offset-4"
          >
            my.telegram.org
          </a>
          , open API development tools, then create an application or open the one you already have.
          Copy both values below. {replacing && "Link your account again after saving."}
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
            <form.Field name="api_id">
              {(field) => <TextField field={field} label="api_id" />}
            </form.Field>
            <form.Field name="api_hash">
              {(field) => <TextField field={field} label="api_hash" secret />}
            </form.Field>
            {chats}
          </FieldGroup>
          <ErrorAlert error={error} />
        </form>
      </DialogPanel>
      <DialogFooter>
        <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
        <form.Subscribe selector={(state) => state.isSubmitting}>
          {(saving) => (
            <Button type="submit" form={formId} disabled={saving} focusableWhenDisabled={saving}>
              {saving && <Spinner data-icon="inline-start" />}
              Save
            </Button>
          )}
        </form.Subscribe>
      </DialogFooter>
    </>
  )
}
