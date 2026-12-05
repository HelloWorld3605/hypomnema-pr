import { useForm } from "@tanstack/react-form"
import { useQuery } from "@tanstack/react-query"
import { CheckCircle2, Pencil, Plus, Trash2, Wifi, XCircle } from "lucide-react"
import { useId, useState } from "react"

import { listSecretsOptions } from "@/api/generated/@tanstack/react-query.gen"
import type { Provider, ValidateProviderResult } from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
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
import { Input } from "@/components/ui/input"
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { said } from "@/lib/said"

import {
  BLOCKED_CUSTOM_HEADERS,
  MAX_CUSTOM_HEADERS,
  compatibleProviderFormOf,
  compatibleProviderSchema,
  compatibleProviderSourceOf,
  customHeaderMapFromRows,
  customHeaderRowsFromMap,
  isBlockedCustomHeader,
  parseModels,
  switchProtocolBaseUrl,
  validateCustomHeaderRows,
  type CompatibleApiType,
  type CompatibleProtocol,
  type CompatibleProviderForm,
  type CustomHeaderRow,
} from "./api-provider-state"
import { useSaveProvider, useValidateProvider } from "./use-models"

type CompatibleProviderDialogProps =
  | { mode: "create"; provider?: undefined }
  | { mode: "edit"; provider: Provider }

// CompatibleProviderDialog creates or edits an OpenAI-compatible or Anthropic-compatible API provider
// (From: 9router-go AddCompatibleNodeModal.svelte, OmniRoute AddCompatibleProviderModal.tsx, Hypomnema issue #1885).
function CompatibleProviderDialog({ mode, provider }: CompatibleProviderDialogProps) {
  const isCreate = mode === "create"
  const [open, setOpen] = useState(false)
  const formId = useId()
  const save = useSaveProvider()
  const validate = useValidateProvider()

  const secrets = useQuery({
    ...listSecretsOptions(),
    select: (page) => page.data,
    enabled: open,
  })

  const [customHeaders, setCustomHeaders] = useState<CustomHeaderRow[]>(() =>
    customHeaderRowsFromMap(provider?.custom_headers),
  )
  const [headersError, setHeadersError] = useState<string | null>(null)
  const [testApiKey, setTestApiKey] = useState("")
  const [testModel, setTestModel] = useState("")
  const [probeResult, setProbeResult] = useState<ValidateProviderResult | null>(null)

  const form = useForm({
    defaultValues: compatibleProviderFormOf(provider),
    validators: { onSubmit: compatibleProviderSchema },
    onSubmit: ({ value }: { value: CompatibleProviderForm }) => {
      const headerErr = validateCustomHeaderRows(customHeaders)
      if (headerErr) {
        setHeadersError(headerErr)
        return
      }
      setHeadersError(null)

      const name = value.name.trim()
      const source = compatibleProviderSourceOf(value, customHeaders)
      save.mutate(
        { name, source },
        {
          onSuccess: () => {
            setOpen(false)
            said(isCreate ? `${name} was added` : `${name} was saved`)
          },
        },
      )
    },
  })

  function handleOpenChange(next: boolean) {
    setOpen(next)
    if (next) {
      form.reset(compatibleProviderFormOf(provider))
      setCustomHeaders(customHeaderRowsFromMap(provider?.custom_headers))
      setHeadersError(null)
      setTestApiKey("")
      setTestModel("")
      setProbeResult(null)
      save.reset()
      validate.reset()
    }
  }

  function handleProtocolChange(nextKind: CompatibleProtocol) {
    const prevKind = form.getFieldValue("kind")
    if (prevKind === nextKind) return
    const currentUrl = form.getFieldValue("base_url")
    if (prevKind === "openai_compatible" || prevKind === "anthropic_compatible") {
      const swapped = switchProtocolBaseUrl(currentUrl, prevKind, nextKind)
      if (swapped !== currentUrl) {
        form.setFieldValue("base_url", swapped)
      }
    }
    form.setFieldValue("kind", nextKind)
    if (nextKind !== "openai_compatible") {
      form.setFieldValue("api_type", "chat")
    }
    setProbeResult(null)
  }

  function handleTestConnection() {
    const headerErr = validateCustomHeaderRows(customHeaders)
    if (headerErr) {
      setHeadersError(headerErr)
      return
    }
    setHeadersError(null)
    setProbeResult(null)

    const kind = form.getFieldValue("kind")
    if (kind !== "openai_compatible" && kind !== "anthropic_compatible") return

    const baseUrl = form.getFieldValue("base_url").trim()
    const apiKeyRef = form.getFieldValue("api_key_ref").trim()
    const apiType = form.getFieldValue("api_type")
    const parsedModels = parseModels(form.getFieldValue("models"))
    const modelToTest = testModel.trim() || parsedModels[0] || ""
    const headersMap = customHeaderMapFromRows(customHeaders)

    validate.mutate(
      {
        kind,
        base_url: baseUrl,
        api_type: kind === "openai_compatible" ? apiType : undefined,
        api_key: testApiKey.trim() || undefined,
        api_key_ref: testApiKey.trim() ? undefined : apiKeyRef || undefined,
        test_model: modelToTest || undefined,
        custom_headers: Object.keys(headersMap).length > 0 ? headersMap : undefined,
      },
      {
        onSuccess: (res) => setProbeResult(res),
      },
    )
  }

  function addHeaderRow() {
    if (customHeaders.length >= MAX_CUSTOM_HEADERS) return
    setCustomHeaders((prev) => [...prev, { key: "", value: "" }])
  }

  function updateHeaderRow(index: number, patch: Partial<CustomHeaderRow>) {
    setCustomHeaders((prev) => prev.map((row, i) => (i === index ? { ...row, ...patch } : row)))
    setHeadersError(null)
  }

  function removeHeaderRow(index: number) {
    setCustomHeaders((prev) => prev.filter((_, i) => i !== index))
    setHeadersError(null)
  }

  const secretList = secrets.data ?? []

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogTrigger
        render={
          isCreate ? (
            <Button size="sm">
              <Plus data-icon="inline-start" />
              Add provider
            </Button>
          ) : (
            <Button variant="outline" size="sm" aria-label={`Edit ${provider.name}`}>
              <Pencil data-icon="inline-start" />
              Edit
            </Button>
          )
        }
      />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {isCreate ? "Add compatible provider" : `Edit ${provider.name}`}
          </DialogTitle>
          <DialogDescription>
            {isCreate
              ? "Connect an OpenAI-compatible or Anthropic-compatible API endpoint."
              : `Update the endpoint, Vault key reference, headers, and models served by ${provider.name}.`}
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
              {isCreate && (
                <form.Field name="name">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Name"
                      placeholder="openrouter"
                      description="Lowercase letters, digits, and dashes. Models are served as <name>/<model>."
                    />
                  )}
                </form.Field>
              )}

              {isCreate && (
                <form.Field name="kind">
                  {(field) => (
                    <Field>
                      <FieldLabel>Protocol</FieldLabel>
                      <RadioGroup
                        value={field.state.value}
                        onValueChange={(next) => {
                          if (next === "openai_compatible" || next === "anthropic_compatible") {
                            handleProtocolChange(next)
                          }
                        }}
                      >
                        <div className="grid grid-cols-2 gap-2">
                          <div className="flex items-center gap-2 rounded-lg border px-3 py-2 text-sm has-data-checked:border-primary has-data-checked:bg-primary/5">
                            <RadioGroupItem
                              id={`${formId}-proto-openai`}
                              value="openai_compatible"
                            />
                            <FieldLabel htmlFor={`${formId}-proto-openai`}>
                              OpenAI-compatible
                            </FieldLabel>
                          </div>
                          <div className="flex items-center gap-2 rounded-lg border px-3 py-2 text-sm has-data-checked:border-primary has-data-checked:bg-primary/5">
                            <RadioGroupItem
                              id={`${formId}-proto-anthropic`}
                              value="anthropic_compatible"
                            />
                            <FieldLabel htmlFor={`${formId}-proto-anthropic`}>
                              Anthropic-compatible
                            </FieldLabel>
                          </div>
                        </div>
                      </RadioGroup>
                    </Field>
                  )}
                </form.Field>
              )}

              <form.Subscribe selector={(state) => state.values.kind}>
                {(kind) =>
                  kind === "openai_compatible" ? (
                    <form.Field name="api_type">
                      {(field) => (
                        <Field>
                          <FieldLabel htmlFor={`${formId}-api-type`}>API type</FieldLabel>
                          <Select
                            value={field.state.value}
                            onValueChange={(next) => {
                              if (next === "chat" || next === "responses") {
                                field.handleChange(next as CompatibleApiType)
                              }
                            }}
                          >
                            <SelectTrigger id={`${formId}-api-type`} width="full">
                              <SelectValue>
                                {(val: string) =>
                                  val === "responses"
                                    ? "Responses API (/responses)"
                                    : "Chat Completions (/chat/completions)"
                                }
                              </SelectValue>
                            </SelectTrigger>
                            <SelectContent>
                              <SelectItem value="chat">
                                Chat Completions (/chat/completions)
                              </SelectItem>
                              <SelectItem value="responses">Responses API (/responses)</SelectItem>
                            </SelectContent>
                          </Select>
                        </Field>
                      )}
                    </form.Field>
                  ) : null
                }
              </form.Subscribe>

              <form.Field name="base_url">
                {(field) => (
                  <TextField
                    field={field}
                    label="Base URL"
                    placeholder="https://api.example.com/v1"
                    description="Trailing slashes and known lane paths (/chat/completions, /messages, /responses) are normalized."
                  />
                )}
              </form.Field>

              <form.Field name="api_key_ref">
                {(field) => (
                  <div className="flex flex-col gap-2">
                    <TextField
                      field={field}
                      label="Vault key reference"
                      placeholder="vault:openrouter-key"
                      description="Where the API key is kept (such as vault:name). Never paste the key itself."
                    />
                    {secretList.length > 0 && (
                      <div className="flex items-center gap-2">
                        <span className="text-xs text-muted-foreground">Pick from Vault:</span>
                        <Select
                          value={
                            field.state.value.startsWith("vault:")
                              ? field.state.value.slice("vault:".length)
                              : ""
                          }
                          onValueChange={(next) => {
                            if (next) {
                              field.handleChange(`vault:${next}`)
                            }
                          }}
                        >
                          <SelectTrigger aria-label="Pick Vault secret" size="sm">
                            <SelectValue placeholder="Select a secret…" />
                          </SelectTrigger>
                          <SelectContent>
                            {secretList.map((secret) => (
                              <SelectItem key={secret.name} value={secret.name}>
                                {secret.name}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      </div>
                    )}
                  </div>
                )}
              </form.Field>

              <form.Subscribe selector={(state) => state.values.kind}>
                {(kind) =>
                  kind === "openai_compatible" || kind === "anthropic_compatible" ? (
                    <div className="flex flex-col gap-2.5 rounded-lg border bg-muted/20 p-3">
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-xs font-medium">Test connection</span>
                        <Button
                          type="button"
                          variant="outline"
                          size="sm"
                          disabled={validate.isPending}
                          onClick={handleTestConnection}
                        >
                          {validate.isPending ? (
                            <Spinner data-icon="inline-start" />
                          ) : (
                            <Wifi data-icon="inline-start" />
                          )}
                          Test connection
                        </Button>
                      </div>
                      <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                        <Input
                          type="password"
                          aria-label="Test API key (optional)"
                          placeholder="Optional test key (not saved)"
                          value={testApiKey}
                          onChange={(event) => setTestApiKey(event.target.value)}
                          autoComplete="new-password"
                        />
                        <Input
                          aria-label="Test model ID (optional)"
                          placeholder="Optional test model ID"
                          value={testModel}
                          onChange={(event) => setTestModel(event.target.value)}
                        />
                      </div>
                      <p className="text-xs text-muted-foreground">
                        Uses the Vault reference above if no test key is entered.
                      </p>
                      {validate.error ? <ErrorAlert error={validate.error} /> : null}
                      {probeResult && (
                        <div className="flex flex-wrap items-center gap-2 text-xs">
                          {probeResult.valid ? (
                            <>
                              <Badge variant="success">
                                <CheckCircle2 className="mr-1 size-3" />
                                Connected
                              </Badge>
                              {probeResult.method && (
                                <span className="text-muted-foreground">
                                  via {probeResult.method}
                                </span>
                              )}
                              {typeof probeResult.models_count === "number" && (
                                <span className="text-muted-foreground">
                                  · {probeResult.models_count} models found
                                </span>
                              )}
                            </>
                          ) : (
                            <div className="flex items-start gap-1.5 text-destructive">
                              <XCircle className="mt-0.5 size-3.5 shrink-0" />
                              <span>{probeResult.error || "Connection test failed"}</span>
                            </div>
                          )}
                        </div>
                      )}
                    </div>
                  ) : null
                }
              </form.Subscribe>

              <Field data-invalid={Boolean(headersError) || undefined}>
                <div className="flex items-center justify-between gap-2">
                  <FieldLabel>Custom headers</FieldLabel>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={customHeaders.length >= MAX_CUSTOM_HEADERS}
                    onClick={addHeaderRow}
                  >
                    <Plus data-icon="inline-start" />
                    Add header
                  </Button>
                </div>
                {customHeaders.length > 0 && (
                  <div className="flex flex-col gap-2">
                    {customHeaders.map((row, index) => {
                      const blocked = row.key.trim() !== "" && isBlockedCustomHeader(row.key)
                      return (
                        <div key={index} className="flex items-center gap-2">
                          <Input
                            aria-label={`Header name ${index + 1}`}
                            placeholder="X-Custom-Header"
                            value={row.key}
                            aria-invalid={blocked}
                            onChange={(event) =>
                              updateHeaderRow(index, { key: event.target.value })
                            }
                          />
                          <Input
                            aria-label={`Header value ${index + 1}`}
                            placeholder="value"
                            value={row.value}
                            onChange={(event) =>
                              updateHeaderRow(index, { value: event.target.value })
                            }
                          />
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            aria-label={`Remove header ${index + 1}`}
                            onClick={() => removeHeaderRow(index)}
                          >
                            <Trash2 className="size-4" />
                          </Button>
                        </div>
                      )
                    })}
                  </div>
                )}
                <FieldDescription>
                  Blocked gateway-owned headers: {BLOCKED_CUSTOM_HEADERS.join(", ")}.
                </FieldDescription>
                {headersError && <FieldError errors={[{ message: headersError }]} />}
              </Field>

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
            {isCreate ? "Add provider" : "Save"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export function AddProviderDialog() {
  return <CompatibleProviderDialog mode="create" />
}

export function EditApiProviderDialog({ provider }: { provider: Provider }) {
  return <CompatibleProviderDialog mode="edit" provider={provider} />
}
