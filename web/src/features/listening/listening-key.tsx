import { useForm } from "@tanstack/react-form"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { ExternalLink, KeyRound } from "lucide-react"
import { useId, useState } from "react"
import { z } from "zod"

import "@/api/client"
import { getListeningQueryKey } from "@/api/generated/@tanstack/react-query.gen"
import { setListeningKey } from "@/api/generated/sdk.gen"
import type { ListeningBackend, ListeningKey, ListeningSource } from "@/api/generated/types.gen"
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

import { backendName } from "./listening-state"

// The API key a backend reads with (issue #1293), under that backend on its source's card: only whether the vault
// holds it, what it adds and where to get one (last30days' setup wizard), and a dialog that takes a key in its place,
// a password field never filled with the key kept, as the Web search page's AddKeyDialog (web-search-screen.tsx).

// KeyLine is a keyed backend's key: kept or not, what it adds, where to get one, and Add or Replace.
export function KeyLine({
  source,
  backend,
}: {
  source: ListeningSource
  backend: ListeningBackend
}) {
  const key = backend.key
  if (!key) return null

  return (
    <span className="flex flex-col gap-1 pt-1">
      <span className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="flex items-center gap-1 text-foreground">
          <KeyRound className="size-3.5" aria-hidden />
          {key.present ? `Key kept in the vault as ${key.secret}` : "No key yet"}
        </span>
        <span className="relative z-20">
          <KeyDialog source={source} backend={backend} keyed={key} />
        </span>
      </span>
      <span className="text-muted-foreground">{key.adds}</span>
    </span>
  )
}

const keySchema = z.object({ key: z.string().trim().min(1, "Paste the key.") })

function KeyDialog({
  source,
  backend,
  keyed,
}: {
  source: ListeningSource
  backend: ListeningBackend
  keyed: ListeningKey
}) {
  const formId = useId()
  const [open, setOpen] = useState(false)
  const name = backendName(backend.name)
  const queryClient = useQueryClient()
  const save = useMutation({
    mutationFn: async (key: string) =>
      (
        await setListeningKey({
          path: { source: source.name, backend: backend.name },
          body: { key },
        })
      ).data,
    onSuccess: (listening) => {
      queryClient.setQueryData(getListeningQueryKey(), listening)
      said(`${source.label}'s key is kept in the vault as ${keyed.secret}`)
    },
  })
  const form = useForm({
    defaultValues: { key: "" },
    validators: { onSubmit: keySchema },
    onSubmit: async ({ value }) => {
      await save.mutateAsync(value.key.trim())
      // Closing from here skips onOpenChange's reset: the field is emptied now, so Replace key never opens on the
      // key just saved (review round 1 of PR #1385).
      form.reset()
      save.reset()
      setOpen(false)
    },
  })

  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next)
        if (!next) {
          form.reset()
          save.reset()
        }
      }}
    >
      <DialogTrigger
        render={
          <Button
            variant={keyed.present ? "ghost" : "outline"}
            size="sm"
            aria-label={`${keyed.present ? "Replace" : "Add"} ${source.label}'s API key`}
          >
            <KeyRound data-icon="inline-start" />
            {keyed.present ? "Replace key" : "Add key"}
          </Button>
        }
      />
      <DialogContent size="sm">
        <DialogHeader>
          <DialogTitle>{name}</DialogTitle>
          <DialogDescription>
            {keyed.present
              ? "A new key takes the place of the one kept; the next search reads with it."
              : `With a key, ${source.label} is read through its API first.`}{" "}
            <a
              href={keyed.get_url}
              target="_blank"
              rel="noreferrer"
              className="inline-flex items-center gap-1 underline underline-offset-4"
            >
              Get a key
              <ExternalLink className="size-3" aria-hidden />
            </a>
          </DialogDescription>
        </DialogHeader>
        <DialogPanel>
          <form
            id={formId}
            autoComplete="off"
            noValidate
            onSubmit={(event) => {
              event.preventDefault()
              void form.handleSubmit()
            }}
          >
            <FieldGroup>
              <form.Field name="key">
                {(field) => (
                  <TextField
                    field={field}
                    label="API key"
                    secret
                    placeholder="Paste the key"
                    description={`Kept in the vault as ${keyed.secret} and never shown again.`}
                  />
                )}
              </form.Field>
            </FieldGroup>
          </form>
        </DialogPanel>
        <ErrorAlert error={save.error} />
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button
            type="submit"
            form={formId}
            focusableWhenDisabled={save.isPending}
            disabled={save.isPending}
          >
            {save.isPending && <Spinner data-icon="inline-start" />}
            Save key
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
