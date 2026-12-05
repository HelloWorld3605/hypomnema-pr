import type {
  CoolingCode,
  GatewayRequest,
  GatewayRequestSource,
  GatewayUsage,
} from "@/api/generated/types.gen"
import { modelName } from "@/lib/model-name"

import { duration, money, outcome, rate, units, type Tone } from "./usage-state"

// RequestStatusFilter is the status facet for the Request Logs bar (learned from OmniRoute RequestLoggerV2.tsx).
export type RequestStatusFilter = "all" | "ok" | "failed" | "retried"

// RequestSourceFilter is who recorded the rows shown: the gateway for its requests, or a worker that calls its model
// from its node, the native agy worker, for its turns (issue #2118).
export type RequestSourceFilter = "all" | GatewayRequestSource

export type RequestLogsFilter = {
  status: RequestStatusFilter
  source: RequestSourceFilter
  provider: string
  model: string
  keyId: string
  accountId: string
  search: string
}

export const emptyRequestLogsFilter: RequestLogsFilter = {
  status: "all",
  source: "all",
  provider: "",
  model: "",
  keyId: "",
  accountId: "",
  search: "",
}

export function countActiveRequestFilters(filter: RequestLogsFilter): number {
  let count = 0
  if (filter.status !== "all") count += 1
  if (filter.source !== "all") count += 1
  if (filter.provider !== "") count += 1
  if (filter.model !== "") count += 1
  if (filter.keyId !== "") count += 1
  if (filter.accountId !== "") count += 1
  if (filter.search.trim() !== "") count += 1
  return count
}

export function hasActiveRequestFilters(filter: RequestLogsFilter): boolean {
  return countActiveRequestFilters(filter) > 0
}

type FilterOption = { value: string; label: string }

type RequestFilterOptions = {
  providers: FilterOption[]
  models: FilterOption[]
  keys: FilterOption[]
  accounts: FilterOption[]
}

// deriveRequestFilterOptions merges options from the period's usage summary and the current page of requests
// so dropdowns keep complete choices even when a filter narrows the visible rows.
export function deriveRequestFilterOptions(
  usage: GatewayUsage | undefined,
  rows: readonly GatewayRequest[],
): RequestFilterOptions {
  const providerSet = new Set<string>()
  const modelSet = new Set<string>()
  const keyMap = new Map<string, string>()
  const accountMap = new Map<string, string>()

  if (usage) {
    for (const p of usage.by_provider) {
      if (p.provider) providerSet.add(p.provider)
    }
    for (const m of usage.by_model) {
      if (m.name) modelSet.add(m.name)
    }
    for (const k of usage.by_key) {
      // Only individual gateway keys carry a gwk* id matching gateway_usage.key_id; aggregate groups
      // ("workers", "chats", "bot_*", "owner") do not map 1:1 to key_id.
      if (k.id.startsWith("gwk")) {
        keyMap.set(k.id, k.name || k.id)
      }
    }
    for (const a of usage.by_account) {
      if (a.id) accountMap.set(a.id, a.name || a.id)
    }
  }

  for (const r of rows) {
    if (r.provider) providerSet.add(r.provider)
    if (r.model) modelSet.add(r.model)
    if (r.key_id) keyMap.set(r.key_id, r.key_name || r.key_id)
    if (r.account_id) accountMap.set(r.account_id, r.account_label || r.account_id)
  }

  const byLabel = (a: FilterOption, b: FilterOption) => a.label.localeCompare(b.label)

  return {
    providers: Array.from(providerSet)
      .map((value) => ({ value, label: value }))
      .sort(byLabel),
    models: Array.from(modelSet)
      .map((value) => ({ value, label: modelName(value) }))
      .sort(byLabel),
    keys: Array.from(keyMap.entries())
      .map(([value, label]) => ({ value, label }))
      .sort(byLabel),
    accounts: Array.from(accountMap.entries())
      .map(([value, label]) => ({ value, label }))
      .sort(byLabel),
  }
}

// sourceLabel names who recorded a row (issue #2118): the gateway for a request it served, or the worker for a turn
// its node reported, which never went through the gateway.
export function sourceLabel(source: GatewayRequestSource): string {
  return source === "worker" ? "Worker" : "Gateway"
}

// sourceTitle says what a source means, for its badge's tooltip and the filter.
export function sourceTitle(source: GatewayRequestSource): string {
  return source === "worker"
    ? "A turn of a worker that calls its model from its node (agy), reported by the node when the turn ended."
    : "A request the model gateway served."
}

// coolingCodeLabel translates a gateway cooling code into plain words.
export function coolingCodeLabel(code: CoolingCode): string {
  switch (code) {
    case "usage_limit":
      return "Usage limit"
    case "rate_limit":
      return "Rate limit"
    case "billing":
      return "Billing"
    case "auth":
      return "Auth error"
    case "overloaded":
      return "Overloaded"
    case "unknown":
      return "Cooldown"
  }
}

export type ResilienceBadge = {
  key: string
  label: string
  tone: Tone
  title: string
}

// getResilienceBadges derives read-only recovery badges from a request's attempt, cooling, and refusal
// metadata (learned from OmniRoute requestLoggerResilience.ts).
export function getResilienceBadges(
  request: Pick<
    GatewayRequest,
    "attempts" | "outcome" | "account_id" | "cooling_code" | "moved_on_reason" | "refusal"
  >,
): ResilienceBadge[] {
  const badges: ResilienceBadge[] = []
  const coolingText = request.cooling_code ? coolingCodeLabel(request.cooling_code) : undefined
  const detailParts: string[] = []
  if (coolingText) detailParts.push(`Moved on after: ${coolingText}`)
  if (request.moved_on_reason) detailParts.push(request.moved_on_reason)
  const detail = detailParts.join(" — ")

  if (request.attempts > 1) {
    if (request.outcome === "ok") {
      const rotated = Boolean(request.account_id)
      badges.push({
        key: rotated ? "rotated" : "fallback",
        label: rotated ? "Rotated" : "Fallback",
        tone: "warning",
        title:
          detail ||
          (rotated
            ? `Recovered by rotating accounts across ${request.attempts} attempts.`
            : `Recovered via fallback target across ${request.attempts} attempts.`),
      })
    }

    badges.push({
      key: "attempts",
      label: `${request.attempts} attempts`,
      tone: "secondary",
      title:
        detail ||
        (request.outcome === "ok"
          ? `Tried ${request.attempts} targets; the last one served the request.`
          : `Tried ${request.attempts} targets before ending.`),
    })
  } else if (request.cooling_code) {
    badges.push({
      key: "cooling",
      label: coolingText ?? "Cooldown",
      tone: "warning",
      title: detail || `Triggered cooldown: ${coolingText ?? request.cooling_code}`,
    })
  }

  if (request.refusal === "policy_refusal") {
    badges.push({
      key: "policy-refusal",
      label: "Policy refusal",
      tone: "destructive",
      title: "The provider refused the request for its safety policy.",
    })
  }

  return badges
}

// buildRequestCopyText composes all visible details of a request into a single clipboard block
// (learned from OmniRoute RequestLoggerDetail.tsx buildCopyAllText).
export function buildRequestCopyText(request: GatewayRequest): string {
  const o = outcome(request.outcome)
  const lines: string[] = [
    `Request ID: ${request.id}`,
    `Time: ${request.created_at}`,
    `Source: ${sourceLabel(request.source)} (${request.source})`,
    `Outcome: ${o.label} (${request.outcome})`,
    `HTTP Status: ${request.status > 0 ? String(request.status) : "None"}`,
    `Asked for: ${request.model}`,
    `Provider: ${request.provider}`,
    `Upstream model: ${request.upstream_model}`,
  ]

  if (request.account_label || request.account_id) {
    lines.push(`Account: ${request.account_label ?? request.account_id}`)
  }

  lines.push(`Key: ${request.key_name} (${request.key_id})`)
  lines.push(
    `Targets tried: ${request.attempts === 1 ? "1" : `${request.attempts}, the last served`}`,
  )

  if (request.cooling_code) {
    lines.push(
      `Cooling reason: ${coolingCodeLabel(request.cooling_code)} (${request.cooling_code})`,
    )
  }
  if (request.moved_on_reason) {
    lines.push(`Moved on: ${request.moved_on_reason}`)
  }
  if (request.refusal) {
    lines.push(`Refusal: ${request.refusal}`)
  }

  lines.push(`Stream: ${request.stream ? "Yes" : "No"}`)
  lines.push(`Took: ${duration(request.duration_ms)}`)

  if (request.ttft_ms !== undefined) {
    lines.push(`First token: ${duration(request.ttft_ms)}`)
  }
  if (request.tokens_per_second !== undefined) {
    lines.push(`Speed: ${rate(request.tokens_per_second)}`)
  }

  lines.push(`Tokens in: ${request.prompt_tokens.toLocaleString("en-US")}`)
  lines.push(`From cache: ${request.cached_tokens.toLocaleString("en-US")}`)
  lines.push(`Tokens out: ${request.completion_tokens.toLocaleString("en-US")}`)
  lines.push(`Reasoning: ${request.reasoning_tokens.toLocaleString("en-US")}`)

  const otherUnits = units(request)
  if (otherUnits) {
    lines.push(`Other use: ${otherUnits}`)
  }

  lines.push(
    `Written to cache: ${
      request.cache_write_1h_tokens > 0
        ? `${request.cache_write_tokens.toLocaleString("en-US")} (${request.cache_write_1h_tokens.toLocaleString("en-US")} for 1h)`
        : request.cache_write_tokens.toLocaleString("en-US")
    }`,
  )

  lines.push(
    `API cost: ${
      request.cost_micros === undefined
        ? "None"
        : `${money(request.cost_micros)} as ${request.priced_model ?? request.upstream_model}`
    }`,
  )

  if (request.estimated) {
    lines.push("Estimated: Yes (provider reported no usage)")
  }

  if (request.error) {
    lines.push("", "Error:", request.error)
  }

  return lines.join("\n")
}

// resolveInitialVisibility is SSR-safe: assumes visible when document is absent, and reads the
// real visibilityState in the browser (learned from OmniRoute requestLoggerSignature.ts).
export function resolveInitialVisibility(): boolean {
  return typeof document === "undefined" || document.visibilityState === "visible"
}

// shouldAutoRefresh gates live polling on user opt-in, visible tab, and being on page 1 (offset === 0),
// so background tabs and deep pagination never churn network or state (learned from OmniRoute).
export function shouldAutoRefresh(enabled: boolean, visible: boolean, offset: number): boolean {
  return enabled && visible && offset === 0
}

// computeRequestsSignature produces a deterministic snapshot signature for a page of request rows
// so identical poll responses skip unnecessary UI state updates (learned from OmniRoute).
export function computeRequestsSignature(rows: readonly GatewayRequest[] | undefined): string {
  if (!Array.isArray(rows) || rows.length === 0) return ""
  return rows
    .map((r) =>
      JSON.stringify([
        r.id,
        r.outcome,
        r.status,
        r.attempts,
        r.duration_ms,
        r.prompt_tokens,
        r.completion_tokens,
        r.cached_tokens,
        r.error ?? "",
        r.cooling_code ?? "",
        r.moved_on_reason ?? "",
      ]),
    )
    .join("|")
}
