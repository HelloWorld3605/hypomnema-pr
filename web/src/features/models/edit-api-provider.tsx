import { useForm } from "@tanstack/react-form"
import { Pencil } from "lucide-react"
import { useId, useState } from "react"

import type { Provider } from "@/api/generated/types.gen"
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
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { said } from "@/lib/said"

import {
  apiProviderFormOf,
  apiProviderSchema,
  apiProviderSourceOf,
  type ApiProviderForm,
} from "./api-provider-state"
import { useApplyProvider } from "./use-models"

// EditApiProviderDialog edits an API-key provider's endpoint, Vault key reference and model list via ApplyProvider
// (issue #1885). From Helicone and Coder: the key is shown and edited only as a reference, never its secret value.
export function EditApiProviderDialog({ provider }: { provider: Provider }) {
  const [open, setOpen] = useState(false)
  const formId = useId()
  const apply = useApplyProvider(provider.name)

  const form = useForm({
    defaultValues: apiProviderFormOf(provider),
    validators: { onSubmit: apiProviderSchema },
    onSubmit: ({ value }: { value: ApiProviderForm }) => {
      apply.mutate(apiProviderSourceOf(provider, value), {
        onSuccess: () => {
          setOpen(false)
          said(`${provider.name} was saved`)
        },
      })
    },
  })

  function change(next: boolean) {
    setOpen(next)
    if (next) {
      form.reset(apiProviderFormOf(provider))
      apply.reset()
    }
  }

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger
        render={
          <Button variant="outline" size="sm" aria-label={`Edit ${provider.name}`}>
            <Pencil data-icon="inline-start" />
            Edit
          </Button>
        }
      />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Edit {provider.name}</DialogTitle>
          <DialogDescription>
            Update the endpoint, Vault key reference and models served by this{" "}
            {provider.kind === "anthropic" ? "Anthropic" : "OpenAI-compatible"} provider.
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
              <form.Field name="base_url">
                {(field) => (
                  <TextField
                    field={field}
                    label="Base URL"
                    placeholder="https://api.example.com/v1"
                    description="Leave empty to use the provider's default endpoint."
                  />
                )}
              </form.Field>
              <form.Field name="api_key_ref">
                {(field) => (
                  <TextField
                    field={field}
                    label="Vault key reference"
                    placeholder="vault:openrouter-key"
                    description="Where the API key is kept (such as vault:name). Never paste the key itself."
                  />
                )}
              </form.Field>
              <form.Field name="models">
                {(field) => {
                  const invalid = field.state.meta.isTouched && !field.state.meta.isValid
                  return (
                    <Field data-invalid={invalid || undefined}>
                      <FieldLabel htmlFor={`${formId}-models`}>Models</FieldLabel>
                      <Textarea
                        id={`${formId}-models`}
                        name={field.name}
                        value={field.state.value}
                        onBlur={field.handleBlur}
                        onChange={(event) => field.handleChange(event.target.value)}
                        aria-invalid={invalid}
                        rows={4}
                        spellCheck={false}
                        placeholder="deepseek-v4"
                      />
                      <FieldDescription>
                        One model ID per line, or separated by commas.
                      </FieldDescription>
                      {invalid && <FieldError errors={field.state.meta.errors} />}
                    </Field>
                  )
                }}
              </form.Field>
            </FieldGroup>
          </form>
        </DialogPanel>
        <ErrorAlert error={apply.error} />
        <DialogFooter>
          <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
          <Button
            type="submit"
            form={formId}
            focusableWhenDisabled={apply.isPending}
            disabled={apply.isPending}
          >
            {apply.isPending && <Spinner data-icon="inline-start" />}
            Save
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
