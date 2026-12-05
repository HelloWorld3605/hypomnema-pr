import { z } from "zod"

import type { Provider } from "@/api/generated/types.gen"

// Form state and YAML serialization for creating/editing compatible API providers (From: 9router-go
// AddCompatibleNodeModal.svelte, OmniRoute AddCompatibleProviderModal.tsx, Hypomnema issue #1885). Validation mirrors
// internal/controlplane/orchestration/profilestore/providers.go & compatible.go.

const providerNamePattern = /^[a-z0-9][a-z0-9-]{0,62}$/
const keyRefPattern = /^[A-Za-z_][A-Za-z0-9_./:-]{0,99}$/
const headerNamePattern = /^[A-Za-z0-9!#$%&'*+\-.^_`|~]+$/
const secretPrefixes = ["sk-", "sk_", "hyp_", "ghp_", "gho_", "github_pat_", "xox", "AKIA"]

export type CompatibleProtocol = "openai_compatible" | "anthropic_compatible"
export type CompatibleApiType = "chat" | "responses"

export const DEFAULT_BASE_URLS: Record<CompatibleProtocol, string> = {
  openai_compatible: "https://api.openai.com/v1",
  anthropic_compatible: "https://api.anthropic.com/v1",
}

export const BLOCKED_CUSTOM_HEADERS = [
  "authorization",
  "host",
  "content-length",
  "content-type",
  "connection",
  "transfer-encoding",
  "cookie",
] as const

export const MAX_CUSTOM_HEADERS = 20

export type CustomHeaderRow = {
  key: string
  value: string
}

function looksLikeSecret(value: string) {
  return secretPrefixes.some((prefix) => value.startsWith(prefix))
}

export function isBlockedCustomHeader(name: string): boolean {
  const lower = name.trim().toLowerCase()
  return (BLOCKED_CUSTOM_HEADERS as readonly string[]).includes(lower)
}

// switchProtocolBaseUrl preserves user-typed Base URLs and only swaps when empty or still equal to the old default
// (From: 9router-go AddCompatibleNodeModal.svelte:247-255).
export function switchProtocolBaseUrl(
  currentBaseUrl: string,
  from: CompatibleProtocol,
  to: CompatibleProtocol,
): string {
  const trimmed = currentBaseUrl.trim()
  if (trimmed === "" || trimmed === DEFAULT_BASE_URLS[from]) {
    return DEFAULT_BASE_URLS[to]
  }
  return currentBaseUrl
}

// parseModels splits a textarea of model names (one per line or comma-separated) into trimmed unique entries.
export function parseModels(text: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []

  for (const raw of text.split(/[\r\n,]+/)) {
    const name = raw.trim()
    if (!name || seen.has(name)) continue
    seen.add(name)
    out.push(name)
  }

  return out
}

export function customHeaderRowsFromMap(headers?: Record<string, string>): CustomHeaderRow[] {
  if (!headers) return []
  return Object.entries(headers).map(([key, value]) => ({ key, value }))
}

export function customHeaderMapFromRows(rows: CustomHeaderRow[]): Record<string, string> {
  const out: Record<string, string> = {}
  for (const row of rows) {
    const k = row.key.trim()
    if (!k) continue
    out[k] = row.value.trim()
  }
  return out
}

export function validateCustomHeaderRows(rows: CustomHeaderRow[]): string | null {
  const nonEmpty = rows.filter((row) => row.key.trim() !== "" || row.value.trim() !== "")
  if (nonEmpty.length > MAX_CUSTOM_HEADERS) {
    return `At most ${MAX_CUSTOM_HEADERS} custom headers are allowed`
  }

  const seen = new Set<string>()
  for (const row of nonEmpty) {
    if (/[\r\n\0]/.test(row.key) || /[\r\n\0]/.test(row.value)) {
      return "Header names and values must not contain CR, LF, or NUL characters"
    }
    const key = row.key.trim()
    if (!key) {
      return "Every custom header row with a value must have a header name"
    }
    if (!headerNamePattern.test(key)) {
      return `Invalid header name "${key}"`
    }
    if (isBlockedCustomHeader(key)) {
      return `Header "${key}" is gateway-owned and cannot be overridden`
    }
    const lower = key.toLowerCase()
    if (seen.has(lower)) {
      return `Duplicate header "${key}"`
    }
    seen.add(lower)
  }

  return null
}

const baseUrlField = z
  .string()
  .trim()
  .refine(
    (value) => value === "" || value.startsWith("https://") || value.startsWith("http://"),
    "Must start with http:// or https://",
  )

const apiKeyRefField = z
  .string()
  .trim()
  .refine(
    (value) => value === "" || (keyRefPattern.test(value) && !looksLikeSecret(value)),
    "Name a Vault or environment reference (such as vault:openrouter-key), never the key itself",
  )

const modelsField = z
  .string()
  .refine((value) => parseModels(value).length > 0, "List at least one model name")

export const apiProviderSchema = z.object({
  base_url: baseUrlField,
  api_key_ref: apiKeyRefField,
  models: modelsField,
})

export type ApiProviderForm = z.infer<typeof apiProviderSchema>

export const compatibleProviderSchema = z.object({
  name: z
    .string()
    .trim()
    .refine(
      (value) => providerNamePattern.test(value),
      "Use lowercase letters, digits, and dashes (starting with a letter or digit)",
    ),
  kind: z.enum(["openai_compatible", "anthropic_compatible", "anthropic"]),
  api_type: z.enum(["chat", "responses"]),
  base_url: baseUrlField,
  api_key_ref: apiKeyRefField,
  models: modelsField,
})

export type CompatibleProviderForm = z.infer<typeof compatibleProviderSchema>

export function apiProviderFormOf(provider: Provider): ApiProviderForm {
  return {
    base_url: provider.base_url ?? "",
    api_key_ref: provider.api_key_ref ?? "",
    models: provider.models.join("\n"),
  }
}

export function compatibleProviderFormOf(provider?: Provider): CompatibleProviderForm {
  if (!provider) {
    return {
      name: "",
      kind: "openai_compatible",
      api_type: "chat",
      base_url: DEFAULT_BASE_URLS.openai_compatible,
      api_key_ref: "",
      models: "",
    }
  }

  const kind =
    provider.kind === "anthropic_compatible" || provider.kind === "anthropic"
      ? provider.kind
      : "openai_compatible"

  return {
    name: provider.name,
    kind,
    api_type: provider.api_type === "responses" ? "responses" : "chat",
    base_url: provider.base_url ?? "",
    api_key_ref: provider.api_key_ref ?? "",
    models: provider.models.join("\n"),
  }
}

function serializeProviderYaml(opts: {
  name: string
  kind: string
  baseUrl?: string
  apiKeyRef?: string
  apiType?: string
  customHeaders?: Record<string, string>
  models: string[]
}): string {
  const lines = [`name: ${opts.name.trim()}`, `kind: ${opts.kind}`]
  const baseUrl = (opts.baseUrl ?? "").trim()
  const keyRef = (opts.apiKeyRef ?? "").trim()

  if (baseUrl) lines.push(`base_url: ${JSON.stringify(baseUrl)}`)
  if (keyRef) lines.push(`api_key_ref: ${JSON.stringify(keyRef)}`)
  if (opts.kind === "openai_compatible" && opts.apiType === "responses") {
    lines.push(`api_type: ${JSON.stringify(opts.apiType)}`)
  }
  const headerEntries = Object.entries(opts.customHeaders ?? {})
  if (headerEntries.length > 0) {
    lines.push("custom_headers:")
    for (const [k, v] of headerEntries) {
      lines.push(`  ${JSON.stringify(k)}: ${JSON.stringify(v)}`)
    }
  }
  lines.push(`models: [${opts.models.map((m) => JSON.stringify(m)).join(", ")}]`)

  return `${lines.join("\n")}\n`
}

// apiProviderSourceOf renders the strict YAML document accepted by PUT /providers/{name}.
export function apiProviderSourceOf(provider: Provider, form: ApiProviderForm): string {
  return serializeProviderYaml({
    name: provider.name,
    kind: provider.kind,
    baseUrl: form.base_url,
    apiKeyRef: form.api_key_ref,
    apiType: provider.api_type,
    customHeaders: provider.custom_headers,
    models: parseModels(form.models),
  })
}

export function compatibleProviderSourceOf(
  form: CompatibleProviderForm,
  customHeaders: CustomHeaderRow[],
): string {
  return serializeProviderYaml({
    name: form.name,
    kind: form.kind,
    baseUrl: form.base_url,
    apiKeyRef: form.api_key_ref,
    apiType: form.api_type,
    customHeaders: customHeaderMapFromRows(customHeaders),
    models: parseModels(form.models),
  })
}

// providerWithAddedModelsSource merges newly selected discovered model IDs into an existing provider's YAML.
export function providerWithAddedModelsSource(provider: Provider, addedModels: string[]): string {
  const seen = new Set(provider.models)
  const merged = [...provider.models]
  for (const raw of addedModels) {
    const id = raw.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    merged.push(id)
  }

  return serializeProviderYaml({
    name: provider.name,
    kind: provider.kind,
    baseUrl: provider.base_url,
    apiKeyRef: provider.api_key_ref,
    apiType: provider.api_type,
    customHeaders: provider.custom_headers,
    models: merged,
  })
}
