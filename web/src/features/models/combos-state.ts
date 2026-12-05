import { z } from "zod"

import type {
  ApplyGatewayModelRequest,
  GatewayModel,
  GatewayModelTarget,
  Provider,
} from "@/api/generated/types.gen"
import { modelName } from "@/lib/model-name"

import { providerDisplayName } from "./models-state"

type ProviderKind = Provider["kind"]

// Provider kinds the model gateway has a chat adapter for (internal/controlplane/modelgateway/chat.go).
const SERVED_PROVIDER_KINDS: ReadonlySet<ProviderKind> = new Set<ProviderKind>([
  "openai_compatible",
  "anthropic_compatible",
  "codex_subscription",
  "antigravity_subscription",
  "claude_subscription",
  "opencode_go",
  "opencode_free",
  "qoder",
])

// Matches modelNamePattern in internal/controlplane/modelgateway/gateway.go.
const MODEL_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,99}$/

const optionalTokens = z
  .string()
  .trim()
  .refine(
    (v) => v === "" || /^[1-9]\d*$/.test(v.replaceAll(",", "")),
    "Enter a positive number of tokens.",
  )

export const comboFormSchema = z.object({
  name: z
    .string()
    .trim()
    .min(1, "Enter a model alias or ID.")
    .refine(
      (v) => MODEL_NAME_PATTERN.test(v),
      "Use letters, digits, and . _ : / - (starting with a letter or digit).",
    ),
  targets: z
    .array(
      z.object({
        provider: z.string().min(1),
        upstream_model: z.string().min(1),
      }),
    )
    .min(1, "Add at least one target."),
  context_window: optionalTokens,
  max_output: optionalTokens,
})

export type ComboForm = z.infer<typeof comboFormSchema>

export type TargetHealth = {
  target: GatewayModelTarget
  stale: boolean
  reason?: string
  providerKind?: ProviderKind
}

export type ComboRow = {
  model: GatewayModel
  targets: TargetHealth[]
  staleCount: number
}

type TargetOption = {
  key: string
  provider: string
  providerTitle: string
  providerKind: ProviderKind
  upstreamModel: string
  displayName: string
  hidden: boolean
}

export type TargetOptionGroup = {
  provider: string
  title: string
  kind: ProviderKind
  options: TargetOption[]
}

export function targetKey(target: Pick<GatewayModelTarget, "provider" | "upstream_model">) {
  return `${target.provider}/${target.upstream_model}`
}

// isComboModel reports whether a gateway model is stored in the gateway's table (custom alias or multi-target
// fallback chain) rather than auto-exposed from a subscription.
export function isComboModel(model: GatewayModel): boolean {
  if (model.in_table !== undefined) return model.in_table

  const [first] = model.targets
  return !(
    model.targets.length === 1 && model.name === `${first?.provider}/${first?.upstream_model}`
  )
}

// evaluateTarget checks whether a combo target's provider exists, is served by the gateway, and still offers the
// upstream model (learned from OmniRoute's stale combo model badges).
export function evaluateTarget(
  target: GatewayModelTarget,
  providersByName: ReadonlyMap<string, Provider>,
): TargetHealth {
  const provider = providersByName.get(target.provider)
  if (!provider) {
    return {
      target,
      stale: true,
      reason: `Provider "${target.provider}" is not configured.`,
    }
  }

  if (!SERVED_PROVIDER_KINDS.has(provider.kind)) {
    return {
      target,
      stale: true,
      providerKind: provider.kind,
      reason: `Provider "${target.provider}" is not served by the gateway.`,
    }
  }

  if (!provider.models.includes(target.upstream_model)) {
    return {
      target,
      stale: true,
      providerKind: provider.kind,
      reason: `Model "${target.upstream_model}" is not offered by "${target.provider}".`,
    }
  }

  return {
    target,
    stale: false,
    providerKind: provider.kind,
  }
}

export function comboRowsOf(models: GatewayModel[], providers: Provider[]): ComboRow[] {
  const providersByName = new Map(providers.map((p) => [p.name, p] as const))

  return models
    .filter(isComboModel)
    .map((model) => {
      const targets = model.targets.map((target) => evaluateTarget(target, providersByName))
      const staleCount = targets.filter((t) => t.stale).length
      return { model, targets, staleCount }
    })
    .toSorted((a, b) => a.model.name.localeCompare(b.model.name))
}

export function matchesComboFilter(row: ComboRow, query: string): boolean {
  const terms = query.trim().toLowerCase().split(/\s+/).filter(Boolean)
  if (terms.length === 0) return true

  const haystack = [
    row.model.name,
    ...row.targets.flatMap((t) => [
      t.target.provider,
      t.target.upstream_model,
      targetKey(t.target),
    ]),
  ]
    .join(" ")
    .toLowerCase()

  return terms.every((term) => haystack.includes(term))
}

// targetOptionGroups builds the searchable provider-grouped target list for the Combo editor picker.
export function targetOptionGroups(
  providers: Provider[],
  gatewayModels: GatewayModel[],
): TargetOptionGroup[] {
  const displayNames = new Map<string, string>()
  for (const m of gatewayModels) {
    if (m.display_name && m.targets.length === 1) {
      displayNames.set(targetKey(m.targets[0]!), m.display_name)
    }
  }

  const groups: TargetOptionGroup[] = []
  for (const provider of providers) {
    if (!SERVED_PROVIDER_KINDS.has(provider.kind) || provider.models.length === 0) continue

    const hidden = new Set(provider.hidden_models)
    const title = providerDisplayName(provider)
    const options: TargetOption[] = provider.models.map((upstreamModel) => {
      const key = `${provider.name}/${upstreamModel}`
      return {
        key,
        provider: provider.name,
        providerTitle: title,
        providerKind: provider.kind,
        upstreamModel,
        displayName: displayNames.get(key) ?? modelName(upstreamModel),
        hidden: hidden.has(upstreamModel),
      }
    })

    groups.push({
      provider: provider.name,
      title,
      kind: provider.kind,
      options,
    })
  }

  return groups
}

export function moveTarget(
  targets: GatewayModelTarget[],
  index: number,
  delta: -1 | 1,
): GatewayModelTarget[] {
  const nextIndex = index + delta
  if (index < 0 || index >= targets.length || nextIndex < 0 || nextIndex >= targets.length) {
    return targets
  }

  const copy = [...targets]
  const [item] = copy.splice(index, 1)
  copy.splice(nextIndex, 0, item!)
  return copy
}

export function comboFormOf(model?: GatewayModel): ComboForm {
  if (!model) {
    return {
      name: "",
      targets: [],
      context_window: "",
      max_output: "",
    }
  }

  const ctx =
    model.attributes.context_window.source === "set"
      ? (model.attributes.context_window.value?.toString() ?? "")
      : ""
  const maxOut =
    model.attributes.max_output.source === "set"
      ? (model.attributes.max_output.value?.toString() ?? "")
      : ""

  return {
    name: model.name,
    targets: model.targets.map((t) => ({ provider: t.provider, upstream_model: t.upstream_model })),
    context_window: ctx,
    max_output: maxOut,
  }
}

export function comboRequestOf(form: ComboForm): ApplyGatewayModelRequest {
  const parseTokens = (value: string) => {
    const trimmed = value.replaceAll(",", "").trim()
    return trimmed === "" ? undefined : Number(trimmed)
  }

  const contextWindow = parseTokens(form.context_window)
  const maxOutput = parseTokens(form.max_output)

  const body: ApplyGatewayModelRequest = {
    targets: form.targets.map((t) => ({
      provider: t.provider,
      upstream_model: t.upstream_model,
    })),
  }

  if (contextWindow !== undefined || maxOutput !== undefined) {
    body.attributes = {}
    if (contextWindow !== undefined) body.attributes.context_window = contextWindow
    if (maxOutput !== undefined) body.attributes.max_output = maxOutput
  }

  return body
}
