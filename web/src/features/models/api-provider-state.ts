import { z } from "zod"

import type { Provider } from "@/api/generated/types.gen"

// Form state and YAML serialization for editing an API provider (issue #1885). Validation mirrors
// internal/controlplane/orchestration/profilestore/providers.go validProvider: api_key_ref names where the key is
// kept (e.g. vault:openrouter-key), never the key itself.

const keyRefPattern = /^[A-Za-z_][A-Za-z0-9_./:-]{0,99}$/
const secretPrefixes = ["sk-", "sk_", "hyp_", "ghp_", "gho_", "github_pat_", "xox", "AKIA"]

function looksLikeSecret(value: string) {
  return secretPrefixes.some((prefix) => value.startsWith(prefix))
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

export const apiProviderSchema = z.object({
  base_url: z
    .string()
    .trim()
    .refine(
      (value) => value === "" || value.startsWith("https://") || value.startsWith("http://"),
      "Must start with http:// or https://",
    ),
  api_key_ref: z
    .string()
    .trim()
    .refine(
      (value) => value === "" || (keyRefPattern.test(value) && !looksLikeSecret(value)),
      "Name a Vault or environment reference (such as vault:openrouter-key), never the key itself",
    ),
  models: z
    .string()
    .refine((value) => parseModels(value).length > 0, "List at least one model name"),
})

export type ApiProviderForm = z.infer<typeof apiProviderSchema>

export function apiProviderFormOf(provider: Provider): ApiProviderForm {
  return {
    base_url: provider.base_url ?? "",
    api_key_ref: provider.api_key_ref ?? "",
    models: provider.models.join("\n"),
  }
}

// apiProviderSourceOf renders the strict YAML document accepted by PUT /providers/{name}.
export function apiProviderSourceOf(provider: Provider, form: ApiProviderForm): string {
  const lines = [`name: ${provider.name}`, `kind: ${provider.kind}`]
  const baseUrl = form.base_url.trim()
  const keyRef = form.api_key_ref.trim()
  const models = parseModels(form.models)

  if (baseUrl) lines.push(`base_url: ${JSON.stringify(baseUrl)}`)
  if (keyRef) lines.push(`api_key_ref: ${JSON.stringify(keyRef)}`)
  lines.push(`models: [${models.map((m) => JSON.stringify(m)).join(", ")}]`)

  return `${lines.join("\n")}\n`
}
