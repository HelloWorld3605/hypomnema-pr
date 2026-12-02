import { useForm } from "@tanstack/react-form"
import { useMutation } from "@tanstack/react-query"
import {
  Box,
  Brain,
  ChevronDown,
  CircleAlert,
  CircleDollarSign,
  Image,
  Pencil,
  RotateCcw,
  Route,
  ScrollText,
  Type,
} from "lucide-react"
import { useId, useState, type ReactNode } from "react"

import "@/api/client"
import { setGatewayModelAttributes } from "@/api/generated/sdk.gen"
import type { GatewayModel, GatewayModelSource, Provider } from "@/api/generated/types.gen"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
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
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemGroup,
  ItemTitle,
} from "@/components/ui/item"
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { ModelMark } from "@/components/icons/model-mark"
import { ErrorAlert } from "@/components/error-alert"
import { TextField } from "@/components/text-field"
import { said } from "@/lib/said"
import { modelName } from "@/lib/model-name"

import {
  formOf,
  fromModelsDev,
  inputName,
  modelFormSchema,
  settingsOf,
  shortTokens,
  tokensHint,
  type ModelForm,
} from "./gateway-models-state"
import { FILTER_THRESHOLD, matchesFilter, modelsText, type ModelRow } from "./provider-models-state"
import { useHideModel, useRefreshGatewayModels } from "./use-models"

// ProviderModels keeps a model count visible with the provider's details, as OpenClaw does (issue #1491).
// The owner can open the list (issue #1401) to see what a client is told
// of it, its window, largest output, inputs, reasoning and price, as the section "Gateway models" showed them
// (issue #367) and as 9router's provider page shows a model's capabilities (ModelRow.js `caps`). A model made in the
// gateway's table keeps its route and its Edit; one its vendor lists has a switch that hides it from the pickers, as
// t3code's provider settings have (MIT, Copyright (c) 2026 T3 Tools Inc., https://github.com/pingdotgg/t3code;
// apps/web/src/components/settings/ProviderModelsSection.tsx): the hidden ones last and dimmed under their own label,
// a filter above more than eight, and a row switched keeping its place until the page is opened again, so it does not
// move away under the pointer (heldPlacements).
export function ProviderModels({ provider, rows }: { provider: Provider; rows: ModelRow[] }) {
  const [filter, setFilter] = useState("")
  const [held, setHeld] = useState<ReadonlyMap<string, boolean>>(() => new Map())
  const hide = useHideModel(provider.name)

  if (rows.length === 0) return null

  const summary = modelsText(rows)
  const placedHidden = (row: ModelRow) => held.get(row.name) ?? row.hidden
  const shown = [
    ...rows.filter((row) => !placedHidden(row)),
    ...rows.filter((row) => placedHidden(row)),
  ].filter((row) => matchesFilter(row, filter))

  function toggle(row: ModelRow, hidden: boolean) {
    setHeld((now) => (now.has(row.name) ? now : new Map(now).set(row.name, row.hidden)))
    hide.mutate(
      { model: row.upstream, hidden },
      {
        onSuccess: () =>
          said(
            hidden
              ? `${modelName(row.upstream)} is hidden from the pickers`
              : `${modelName(row.upstream)} is shown in the pickers`,
          ),
      },
    )
  }

  return (
    <Collapsible defaultOpen={false} data-testid="provider-models">
      <CollapsibleTrigger
        render={
          <button
            type="button"
            aria-label={`Models · ${summary}`}
            className="group/models flex w-full flex-wrap items-center gap-1 rounded-md px-1 py-1.5 text-start text-xs font-medium outline-none hover:bg-muted/50 focus-visible:ring-2 focus-visible:ring-ring"
          />
        }
      >
        <Box className="size-3.5 shrink-0" aria-hidden />
        Models
        <span className="font-normal text-muted-foreground">· {summary}</span>
        <ChevronDown
          className="ml-auto size-3.5 shrink-0 text-muted-foreground transition-transform group-data-[panel-open]/models:rotate-180"
          aria-hidden
        />
      </CollapsibleTrigger>
      <CollapsibleContent>
        <div className="flex flex-col gap-2 pt-2">
          {rows.length > FILTER_THRESHOLD && (
            <div className="w-56 max-w-full">
              <Input
                value={filter}
                onChange={(event) => setFilter(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key !== "Escape" || !filter) return
                  event.stopPropagation()
                  setFilter("")
                }}
                placeholder="Filter models"
                aria-label={`Filter ${provider.name}'s models`}
                spellCheck={false}
              />
            </div>
          )}
          <ErrorAlert error={hide.error} />
          {shown.length === 0 ? (
            <p className="px-1 text-xs text-muted-foreground">No models match.</p>
          ) : (
            <ItemGroup>
              {shown.map((row, index) => {
                const firstHidden =
                  placedHidden(row) && (index === 0 || !placedHidden(shown[index - 1]!))

                return (
                  <div key={row.name} className="flex flex-col gap-1">
                    {firstHidden && (
                      <p className="px-1 pt-2 text-2xs text-muted-foreground">
                        Hidden from the pickers
                      </p>
                    )}
                    <ModelRowItem
                      row={row}
                      pending={hide.isPending && hide.variables?.model === row.upstream}
                      onHide={(hidden) => toggle(row, hidden)}
                    />
                  </div>
                )
              })}
            </ItemGroup>
          )}
        </div>
      </CollapsibleContent>
    </Collapsible>
  )
}

function ModelRowItem({
  row,
  pending,
  onHide,
}: {
  row: ModelRow
  pending: boolean
  onHide: (hidden: boolean) => void
}) {
  const model = row.gateway
  const a = model?.attributes
  // A model's full name is the one its vendor lists it by (Qoder's, issue #1750), else its id as people read it.
  const words = model?.display_name ?? modelName(row.table ? row.name : row.upstream)

  return (
    <div className={row.hidden ? "opacity-60" : undefined} data-hidden={row.hidden || undefined}>
      <Item variant="muted" size="sm" aria-label={`Model ${row.name}`}>
        <ItemContent>
          <ItemTitle>
            <ModelMark name={row.upstream} className="size-4 shrink-0" />
            <span title={row.name}>{words}</span>
            {row.table && (
              <span
                className="text-2xs font-normal text-muted-foreground"
                title="Made in the gateway's table"
              >
                custom
              </span>
            )}
          </ItemTitle>
          <ItemDescription>
            <span className="flex flex-col gap-1">
              {words !== row.name && (
                <code className="truncate font-mono text-2xs text-muted-foreground">
                  {row.name}
                </code>
              )}
              {row.table && model && (
                <span className="flex items-start gap-1">
                  <Route className="mt-0.5 size-3 shrink-0" aria-hidden />
                  <span>
                    {model.targets
                      .map((t) => `${t.provider} · ${t.upstream_model}`)
                      .join(", then ")}
                  </span>
                </span>
              )}
              {a && (
                <span className="flex flex-wrap items-center gap-1.5">
                  {a.context_window.value ? (
                    <Fact icon={ScrollText} source={a.context_window.source}>
                      {`${shortTokens(a.context_window.value)} context`}
                    </Fact>
                  ) : (
                    <Badge
                      variant="warning"
                      title="models.dev does not know this model: set its window"
                    >
                      <CircleAlert data-icon="inline-start" aria-hidden />
                      Context not known, set it
                    </Badge>
                  )}
                  {a.max_output.value !== undefined && (
                    <Fact icon={Type} source={a.max_output.source}>
                      {`${shortTokens(a.max_output.value)} out`}
                    </Fact>
                  )}
                  {a.input.value && (
                    <Fact icon={Image} source={a.input.source}>
                      {inputName(a.input.value)}
                    </Fact>
                  )}
                  {a.reasoning.value !== undefined && (
                    <Fact icon={Brain} source={a.reasoning.source}>
                      {a.reasoning.value
                        ? a.efforts.value?.length
                          ? `Reasons: ${a.efforts.value.join(", ")}`
                          : "Reasons"
                        : "No reasoning"}
                    </Fact>
                  )}
                  {a.price && (
                    <Fact icon={CircleDollarSign} source="models_dev">
                      {`$${a.price.input} in · $${a.price.output} out per 1M`}
                    </Fact>
                  )}
                </span>
              )}
            </span>
          </ItemDescription>
        </ItemContent>
        <div className="self-start">
          <ItemActions>
            {row.table && model ? (
              <EditGatewayModel model={model} />
            ) : (
              <span title={row.hidden ? "Hidden from the pickers" : "Shown in the pickers"}>
                <Switch
                  size="sm"
                  checked={!row.hidden}
                  disabled={pending}
                  onCheckedChange={(checked) => onHide(!checked)}
                  aria-label={`Show ${words} in the pickers`}
                />
              </span>
            )}
          </ItemActions>
        </div>
      </Item>
    </div>
  )
}

const sourceNames: Record<GatewayModelSource, string> = {
  set: "Set on this model",
  models_dev: "From models.dev",
  codex: "From Codex's own list of models",
  antigravity: "From CLIProxyAPI's list of Antigravity's models",
  opencode_go: "From OpenCode Go's model list",
  qoder: "From Qoder's model list",
  unknown: "Not known",
}

// Fact is one thing a client is told of a model, a chip with its icon as omniroute's CapabilityBadge and new-api's
// capability pills are; one the model sets is marked, and each says where it came from.
function Fact({
  icon: Icon,
  source,
  children,
}: {
  icon: typeof Brain
  source: GatewayModelSource
  children: ReactNode
}) {
  return (
    <Badge
      variant={source === "set" ? "secondary" : "outline"}
      title={sourceNames[source]}
      data-source={source}
    >
      <Icon data-icon="inline-start" aria-hidden />
      {children}
      {source === "set" && <span className="text-foreground">· set</span>}
    </Badge>
  )
}

// Reset puts a field back to its default, as omniroute's override editor does: shown only while the field sets
// a value of its own.
function Reset({ shown, onReset, label }: { shown: boolean; onReset: () => void; label: string }) {
  if (!shown) return null

  return (
    <Button
      type="button"
      variant="ghost"
      size="xs"
      aria-label={`Use the default ${label}`}
      onClick={onReset}
    >
      <RotateCcw data-icon="inline-start" />
      Default
    </Button>
  )
}

const inputItems: Record<ModelForm["input"], string> = {
  auto: "From models.dev",
  text: "Text only",
  "text,image": "Text and image",
}

const reasoningItems: Record<ModelForm["reasoning"], string> = {
  auto: "From models.dev",
  yes: "Reasons",
  no: "Does not reason",
}

// EditGatewayModel is the form for what a model sets of its attributes, a dialog as a gateway key's form is. Each
// field shows models.dev's value where it is empty.
export function EditGatewayModel({ model }: { model: GatewayModel }) {
  const [open, setOpen] = useState(false)
  const refresh = useRefreshGatewayModels()
  const formId = useId()
  const a = model.attributes

  const save = useMutation({
    mutationFn: async (form: ModelForm) =>
      (
        await setGatewayModelAttributes({
          path: { model: model.name },
          body: settingsOf(form),
        })
      ).data,
    onSuccess: async () => {
      await refresh()
      setOpen(false)
      said(`${modelName(model.name)} was saved`)
    },
  })

  const form = useForm({
    defaultValues: formOf(model),
    validators: { onSubmit: modelFormSchema },
    onSubmit: ({ value }) => save.mutate(value),
  })

  function change(next: boolean) {
    setOpen(next)
    if (next) {
      form.reset(formOf(model))
      save.reset()
    }
  }

  const devInput = inputName(a.input.models_dev)
  const devReasoning =
    a.reasoning.models_dev === undefined
      ? undefined
      : a.reasoning.models_dev
        ? "Reasons"
        : "Does not reason"

  return (
    <Dialog open={open} onOpenChange={change}>
      <DialogTrigger
        render={
          <Button variant="ghost" size="sm" aria-label={`Edit ${model.name}`}>
            <Pencil data-icon="inline-start" />
            Edit
          </Button>
        }
      />
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{modelName(model.name)}</DialogTitle>
          <DialogDescription>
            What clients such as pi are told of this model. Leave a field empty to take
            models.dev&apos;s value.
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
              <div className="grid gap-4 sm:grid-cols-2">
                <form.Field name="context_window">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Context window (tokens)"
                      action={
                        <Reset
                          shown={field.state.value !== ""}
                          onReset={() => field.handleChange("")}
                          label="context window"
                        />
                      }
                      {...tokensHint(a.context_window, 128000)}
                    />
                  )}
                </form.Field>
                <form.Field name="max_output">
                  {(field) => (
                    <TextField
                      field={field}
                      label="Largest output (tokens)"
                      action={
                        <Reset
                          shown={field.state.value !== ""}
                          onReset={() => field.handleChange("")}
                          label="largest output"
                        />
                      }
                      {...tokensHint(a.max_output, 16384)}
                    />
                  )}
                </form.Field>
                <form.Field name="input">
                  {(field) => (
                    <Field>
                      <div className="flex items-center justify-between gap-2">
                        <FieldLabel htmlFor={`${formId}-input`}>Input</FieldLabel>
                        <Reset
                          shown={field.state.value !== "auto"}
                          onReset={() => field.handleChange("auto")}
                          label="input"
                        />
                      </div>
                      <Select
                        value={field.state.value}
                        onValueChange={(next) => next && field.handleChange(next)}
                        items={{ ...inputItems, auto: choiceFromModelsDev(devInput) }}
                      >
                        <SelectTrigger id={`${formId}-input`} width="full" aria-label="Input">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {(Object.keys(inputItems) as ModelForm["input"][]).map((v) => (
                            <SelectItem key={v} value={v}>
                              {v === "auto" ? choiceFromModelsDev(devInput) : inputItems[v]}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                      <FieldDescription>
                        An image is sent only to a model that takes one.
                      </FieldDescription>
                    </Field>
                  )}
                </form.Field>
                <form.Field name="reasoning">
                  {(field) => (
                    <Field>
                      <div className="flex items-center justify-between gap-2">
                        <FieldLabel htmlFor={`${formId}-reasoning`}>Reasoning</FieldLabel>
                        <Reset
                          shown={field.state.value !== "auto"}
                          onReset={() => field.handleChange("auto")}
                          label="reasoning"
                        />
                      </div>
                      <Select
                        value={field.state.value}
                        onValueChange={(next) => next && field.handleChange(next)}
                        items={{ ...reasoningItems, auto: choiceFromModelsDev(devReasoning) }}
                      >
                        <SelectTrigger
                          id={`${formId}-reasoning`}
                          width="full"
                          aria-label="Reasoning"
                        >
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {(Object.keys(reasoningItems) as ModelForm["reasoning"][]).map((v) => (
                            <SelectItem key={v} value={v}>
                              {v === "auto" ? choiceFromModelsDev(devReasoning) : reasoningItems[v]}
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    </Field>
                  )}
                </form.Field>
              </div>
              <form.Field name="efforts">
                {(field) => (
                  <TextField
                    field={field}
                    label="Effort levels"
                    action={
                      <Reset
                        shown={field.state.value !== ""}
                        onReset={() => field.handleChange("")}
                        label="effort levels"
                      />
                    }
                    placeholder={a.efforts.models_dev?.join(", ") ?? "low, medium, high"}
                    description={`${fromModelsDev(a.efforts.models_dev?.join(", "))}. Levels among none, minimal, low, medium, high, xhigh and max, separated by commas.`}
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
            Save
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function choiceFromModelsDev(value: string | undefined) {
  return value ? `From models.dev (${value})` : "From models.dev (not known)"
}
