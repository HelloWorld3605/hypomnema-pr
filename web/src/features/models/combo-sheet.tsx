import { useForm } from "@tanstack/react-form"
import { AlertTriangle, ArrowDown, ArrowUp, Plus, Trash2 } from "lucide-react"
import { useState } from "react"

import type { GatewayModel, GatewayModelTarget, Provider } from "@/api/generated/types.gen"
import { ErrorAlert } from "@/components/error-alert"
import { ModelMark, ProviderMark } from "@/components/icons/model-mark"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Separator } from "@/components/ui/separator"
import {
  Sheet,
  SheetClose,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Spinner } from "@/components/ui/spinner"
import { said } from "@/lib/said"

import {
  comboFormOf,
  comboFormSchema,
  comboRequestOf,
  evaluateTarget,
  moveTarget,
  targetKey,
  targetOptionGroups,
  type TargetOptionGroup,
} from "./combos-state"
import { useApplyGatewayModel } from "./use-models"

// ComboSheet creates or edits a gateway-table model (alias / multi-target fallback chain).
// Learned from 9router-go's combo editor and OmniRoute's Combos UI: alias ID, ordered target list
// with searchable provider-model picker, up/down reorder, remove, and optional context/max_output overrides.
export function ComboSheet({
  open,
  onOpenChange,
  editing,
  providers,
  gatewayModels,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  editing?: GatewayModel
  providers: Provider[]
  gatewayModels: GatewayModel[]
}) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" size="lg">
        {open && (
          <ComboSheetBody
            key={editing?.name ?? "new"}
            editing={editing}
            providers={providers}
            gatewayModels={gatewayModels}
            onSaved={() => onOpenChange(false)}
          />
        )}
      </SheetContent>
    </Sheet>
  )
}

function ComboSheetBody({
  editing,
  providers,
  gatewayModels,
  onSaved,
}: {
  editing?: GatewayModel
  providers: Provider[]
  gatewayModels: GatewayModel[]
  onSaved: () => void
}) {
  const isEdit = editing !== undefined
  const save = useApplyGatewayModel()
  const groups = targetOptionGroups(providers, gatewayModels)
  const providersByName = new Map(providers.map((p) => [p.name, p] as const))

  const form = useForm({
    defaultValues: comboFormOf(editing),
    validators: { onSubmit: comboFormSchema },
    onSubmit: async ({ value }) => {
      const name = value.name.trim()
      const body = comboRequestOf(value)
      await save.mutateAsync({ model: name, body })
      said(isEdit ? `Updated combo ${name}` : `Created combo ${name}`)
      onSaved()
    },
  })

  return (
    <form
      className="flex min-h-0 flex-1 flex-col"
      onSubmit={(event) => {
        event.preventDefault()
        void form.handleSubmit()
      }}
    >
      <SheetHeader>
        <SheetTitle>{isEdit ? `Edit ${editing.name}` : "New combo"}</SheetTitle>
        <SheetDescription>
          {isEdit
            ? "Update the fallback order or token limit overrides for this gateway model."
            : "Define a model alias that tries targets in priority order when one is unavailable or limited."}
        </SheetDescription>
      </SheetHeader>

      <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto px-4 pb-4">
        <ErrorAlert error={save.error} />

        <FieldGroup>
          <form.Field name="name">
            {(field) => {
              const invalid = field.state.meta.isTouched && !field.state.meta.isValid
              return (
                <Field data-invalid={invalid || undefined} data-disabled={isEdit || undefined}>
                  <FieldLabel htmlFor="combo-name">Model alias / ID</FieldLabel>
                  <Input
                    id="combo-name"
                    name={field.name}
                    value={field.state.value}
                    onBlur={field.handleBlur}
                    onChange={(event) => field.handleChange(event.target.value)}
                    placeholder="e.g. coding/fast or sonnet-fallback"
                    disabled={isEdit}
                    aria-invalid={invalid || undefined}
                    spellCheck={false}
                  />
                  <FieldDescription>
                    {isEdit
                      ? "The public model ID clients request. Create a new combo to use a different name."
                      : "The public model ID clients pass in the model field (letters, digits, and . _ : / -)."}
                  </FieldDescription>
                  {invalid && <FieldError errors={field.state.meta.errors} />}
                </Field>
              )
            }}
          </form.Field>

          <form.Field name="targets">
            {(field) => {
              const targets = field.state.value
              const invalid = field.state.meta.isTouched && !field.state.meta.isValid
              const chosenKeys = new Set(targets.map(targetKey))

              const addTarget = (target: GatewayModelTarget) => {
                if (chosenKeys.has(targetKey(target))) return
                field.handleChange([...targets, target])
              }

              const removeTarget = (index: number) => {
                field.handleChange(targets.filter((_, i) => i !== index))
              }

              const reorderTarget = (index: number, delta: -1 | 1) => {
                field.handleChange(moveTarget(targets, index, delta))
              }

              return (
                <Field data-invalid={invalid || undefined}>
                  <div className="flex items-center justify-between gap-2">
                    <FieldLabel>Fallback targets</FieldLabel>
                    <TargetPicker groups={groups} chosenKeys={chosenKeys} onPick={addTarget} />
                  </div>
                  <FieldDescription>
                    Tried from top to bottom. When a target fails or is resting, the gateway falls
                    back to the next.
                  </FieldDescription>

                  {targets.length === 0 ? (
                    <div
                      className="rounded-lg border border-dashed px-3 py-5 text-center text-xs text-muted-foreground"
                      data-testid="combo-targets-empty"
                    >
                      No targets added yet. Pick a provider model to start the chain.
                    </div>
                  ) : (
                    <ol
                      className="flex flex-col gap-2"
                      aria-label="Fallback targets"
                      data-testid="combo-targets-list"
                    >
                      {targets.map((target, index) => {
                        const health = evaluateTarget(target, providersByName)
                        const key = targetKey(target)

                        return (
                          <li
                            key={`${key}-${index}`}
                            className="flex items-center gap-2 rounded-lg border bg-card px-3 py-2"
                            data-testid="combo-target-row"
                          >
                            <span className="shrink-0">
                              <Badge variant="outline">
                                <span className="font-mono">{index + 1}</span>
                              </Badge>
                            </span>
                            {health.providerKind ? (
                              <ProviderMark
                                kind={health.providerKind}
                                className="size-4 shrink-0"
                              />
                            ) : (
                              <ModelMark name={target.upstream_model} className="size-4 shrink-0" />
                            )}
                            <div className="flex min-w-0 flex-1 flex-col">
                              <span className="truncate font-mono text-xs font-medium">{key}</span>
                              {health.stale && health.reason && (
                                <span className="flex items-center gap-1 text-xs text-destructive">
                                  <AlertTriangle className="size-3 shrink-0" />
                                  <span className="truncate">{health.reason}</span>
                                </span>
                              )}
                            </div>
                            <div className="flex shrink-0 items-center gap-1">
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={`Move ${key} up`}
                                disabled={index === 0}
                                onClick={() => reorderTarget(index, -1)}
                              >
                                <ArrowUp />
                              </Button>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={`Move ${key} down`}
                                disabled={index === targets.length - 1}
                                onClick={() => reorderTarget(index, 1)}
                              >
                                <ArrowDown />
                              </Button>
                              <Button
                                type="button"
                                variant="ghost"
                                size="icon-sm"
                                aria-label={`Remove ${key}`}
                                onClick={() => removeTarget(index)}
                              >
                                <Trash2 />
                              </Button>
                            </div>
                          </li>
                        )
                      })}
                    </ol>
                  )}

                  {invalid && <FieldError errors={field.state.meta.errors} />}
                </Field>
              )
            }}
          </form.Field>

          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
            <form.Field name="context_window">
              {(field) => {
                const invalid = field.state.meta.isTouched && !field.state.meta.isValid
                return (
                  <Field data-invalid={invalid || undefined}>
                    <FieldLabel htmlFor="combo-context-window">
                      Context window (optional)
                    </FieldLabel>
                    <Input
                      id="combo-context-window"
                      name={field.name}
                      value={field.state.value}
                      onBlur={field.handleBlur}
                      onChange={(event) => field.handleChange(event.target.value)}
                      placeholder="Auto (from first target)"
                      inputMode="numeric"
                      aria-invalid={invalid || undefined}
                    />
                    <FieldDescription>Override reported context tokens.</FieldDescription>
                    {invalid && <FieldError errors={field.state.meta.errors} />}
                  </Field>
                )
              }}
            </form.Field>

            <form.Field name="max_output">
              {(field) => {
                const invalid = field.state.meta.isTouched && !field.state.meta.isValid
                return (
                  <Field data-invalid={invalid || undefined}>
                    <FieldLabel htmlFor="combo-max-output">Max output (optional)</FieldLabel>
                    <Input
                      id="combo-max-output"
                      name={field.name}
                      value={field.state.value}
                      onBlur={field.handleBlur}
                      onChange={(event) => field.handleChange(event.target.value)}
                      placeholder="Auto (from first target)"
                      inputMode="numeric"
                      aria-invalid={invalid || undefined}
                    />
                    <FieldDescription>Override reported max output tokens.</FieldDescription>
                    {invalid && <FieldError errors={field.state.meta.errors} />}
                  </Field>
                )
              }}
            </form.Field>
          </div>
        </FieldGroup>
      </div>

      <Separator />
      <SheetFooter>
        <div className="flex justify-end gap-2">
          <SheetClose render={<Button type="button" variant="outline" />}>Cancel</SheetClose>
          <Button type="submit" disabled={save.isPending}>
            {save.isPending && <Spinner data-icon="inline-start" />}
            {isEdit ? "Save changes" : "Create combo"}
          </Button>
        </div>
      </SheetFooter>
    </form>
  )
}

function TargetPicker({
  groups,
  chosenKeys,
  onPick,
}: {
  groups: TargetOptionGroup[]
  chosenKeys: ReadonlySet<string>
  onPick: (target: GatewayModelTarget) => void
}) {
  const [open, setOpen] = useState(false)

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button type="button" variant="outline" size="sm">
            <Plus data-icon="inline-start" />
            Add target
          </Button>
        }
      />
      <PopoverContent align="end">
        <Command>
          <CommandInput placeholder="Search provider models…" />
          <CommandList>
            <CommandEmpty>No provider models match.</CommandEmpty>
            {groups.map((group) => (
              <CommandGroup key={group.provider} heading={group.title}>
                {group.options.map((option) => {
                  const alreadyAdded = chosenKeys.has(option.key)
                  return (
                    <CommandItem
                      key={option.key}
                      value={`${option.provider} ${option.providerTitle} ${option.upstreamModel} ${option.displayName}`}
                      disabled={alreadyAdded}
                      data-checked={alreadyAdded || undefined}
                      onSelect={() => {
                        onPick({
                          provider: option.provider,
                          upstream_model: option.upstreamModel,
                        })
                        setOpen(false)
                      }}
                    >
                      <ProviderMark kind={option.providerKind} className="size-4 shrink-0" />
                      <span className="flex min-w-0 flex-1 flex-col">
                        <span className="truncate text-sm">{option.displayName}</span>
                        <span className="truncate font-mono text-xs text-muted-foreground">
                          {option.key}
                        </span>
                      </span>
                    </CommandItem>
                  )
                })}
              </CommandGroup>
            ))}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
