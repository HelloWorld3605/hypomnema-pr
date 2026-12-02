import type { GatewayModel, Provider } from "@/api/generated/types.gen"

import { modelName } from "@/lib/model-name"

// What a provider's row lists of its models on the Models page (issue #1401): each model once, inside the provider
// that serves it, with what the gateway tells a client of it. The section "Gateway models" listed the subscriptions'
// models a second time until then; its facts moved to these rows, as 9router's provider page lists a provider's
// models with their capabilities (src/app/(dashboard)/dashboard/providers/[id]/page.js, ModelRow.js `caps`) and
// t3code's settings list each provider's (apps/web/src/components/settings/ProviderModelsSection.tsx).

// A ModelRow is one model of a provider: one its vendor lists, or one made in the gateway's table.
export type ModelRow = {
  // name is what a client calls it: "<provider>/<model>" for a subscription's model, the table's name for one made
  // there, the vendor's own for an API provider's, which the gateway does not list.
  name: string
  // upstream is the vendor's name of the model, which its mark and its words are read from.
  upstream: string
  // gateway is what the gateway serves of it, with its attributes, when it serves it.
  gateway?: GatewayModel
  // table says it was made in the gateway's table: it can be edited, and it has no hide.
  table: boolean
  // hidden says the owner hid it from the pickers.
  hidden: boolean
}

// subscriptionsOwn says the gateway serves a subscription's model under "<provider>/<model>" with no row in its table
// (issue #549, modelgateway subscriptionModel): its attributes are its provider's, not set here.
function subscriptionsOwn(model: GatewayModel) {
  const [t] = model.targets
  return model.targets.length === 1 && model.name === `${t?.provider}/${t?.upstream_model}`
}

// modelRowsOf are a provider's models: first those made in the gateway's table whose first target it is, as 9router
// lists a provider's custom models first ([id]/page.js:1216-1250); then the ones its vendor lists, in its order; the
// hidden ones last, as t3code groups them (ProviderModelsSection.tsx:82-86). A table model with several targets is
// under its first, the one the gateway tries first, and keeps its whole route.
export function modelRowsOf(provider: Provider, gateway: GatewayModel[]): ModelRow[] {
  const byName = new Map(gateway.map((m) => [m.name, m] as const))
  const hidden = new Set(provider.hidden_models)

  const table = gateway
    .filter((m) => !subscriptionsOwn(m) && m.targets[0]?.provider === provider.name)
    .map((m) => ({
      name: m.name,
      upstream: m.targets[0]?.upstream_model ?? m.name,
      gateway: m,
      table: true,
      hidden: false,
    }))

  const vendor = provider.models.map((upstream) => {
    const served = byName.get(`${provider.name}/${upstream}`)
    const own = served && subscriptionsOwn(served) ? served : undefined

    return {
      name: own?.name ?? upstream,
      upstream,
      gateway: own,
      table: false,
      hidden: hidden.has(upstream),
    }
  })

  return [...table, ...vendor.filter((m) => !m.hidden), ...vendor.filter((m) => m.hidden)]
}

// FILTER_THRESHOLD is the number of models above which a provider's list has a filter, t3code's
// (ProviderModelsSection.tsx:31).
export const FILTER_THRESHOLD = 8

// rowTitle is what a row is called: the full name its vendor lists the model by (Qoder's, issue #1750), else its
// id as people read it.
export function rowTitle(row: ModelRow) {
  return row.gateway?.display_name ?? modelName(row.table ? row.name : row.upstream)
}

// matchesFilter keeps a row whose shown name, words or name a client calls it hold the text typed, as t3code's
// filter matches a model's name or slug (ProviderModelsSection.tsx:181-190): "Cantus" finds qoder/cmodel.
export function matchesFilter(row: ModelRow, filter: string) {
  const text = filter.trim().toLowerCase()
  if (text === "") return true

  return [rowTitle(row), modelName(row.upstream), row.name].some((words) =>
    words.toLowerCase().includes(text),
  )
}

// modelsText is what a closed row says of its models: how many, and how many of them are hidden, as t3code's count
// line ("{count} models · {hidden} hidden", ProviderModelsSection.tsx) and OpenClaw's modelsText
// (ui/src/pages/model-providers/provider-row.tsx:40-55).
export function modelsText(rows: ModelRow[]) {
  if (rows.length === 0) return undefined

  const count = rows.length === 1 ? "1 model" : `${rows.length} models`
  const hidden = rows.filter((row) => row.hidden).length

  return hidden > 0 ? `${count} · ${hidden} hidden` : count
}
