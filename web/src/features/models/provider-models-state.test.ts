import { describe, expect, it } from "vitest"

import type { GatewayModel, Provider } from "@/api/generated/types.gen"

import { matchesFilter, modelRowsOf, modelsText, rowTitle } from "./provider-models-state"

const provider = (name: string, models: string[], hidden: string[] = []): Provider => ({
  name,
  kind: "codex_subscription",
  models,
  hidden_models: hidden,
  source: "",
  updated_at: "2026-11-29T10:00:00Z",
})

const served = (name: string, ...targets: [string, string][]): GatewayModel => ({
  name,
  targets: targets.map(([p, m]) => ({ provider: p, upstream_model: m })),
  hidden: false,
  updated_at: "2026-11-29T10:00:00Z",
  attributes: {
    context_window: { source: "unknown" },
    max_output: { source: "unknown" },
    input: { source: "unknown" },
    reasoning: { source: "unknown" },
    efforts: { source: "unknown" },
  },
})

// What the gateway serves: Codex's own two models, a name made in the table served by Codex then by OpenRouter, and
// one served by OpenRouter alone.
const gateway = [
  served("cx/gpt-6.1-sol", ["cx", "gpt-6.1-sol"]),
  served("cx/gpt-6-luna", ["cx", "gpt-6-luna"]),
  served("sol", ["cx", "gpt-6.1-sol"], ["openrouter", "deepseek-v4"]),
  served("deepseek", ["openrouter", "deepseek-v4"]),
]

describe("a provider's models (issue #1401)", () => {
  it("lists the table's models under their first target, then the vendor's, the hidden ones last", () => {
    const rows = modelRowsOf(
      provider("cx", ["gpt-6.1-sol", "gpt-6-luna", "gpt-5"], ["gpt-6.1-sol"]),
      gateway,
    )

    expect(rows.map((r) => [r.name, r.table, r.hidden, r.gateway?.name])).toEqual([
      ["sol", true, false, "sol"],
      ["cx/gpt-6-luna", false, false, "cx/gpt-6-luna"],
      // A model the gateway does not serve, as an API provider's, is named by its vendor's name.
      ["gpt-5", false, false, undefined],
      ["cx/gpt-6.1-sol", false, true, "cx/gpt-6.1-sol"],
    ])
    expect(modelsText(rows)).toBe("4 models · 1 hidden")
  })

  it("lists each served model once across providers", () => {
    const names = [
      ...modelRowsOf(provider("cx", ["gpt-6.1-sol", "gpt-6-luna"]), gateway),
      ...modelRowsOf(provider("openrouter", ["deepseek-v4"]), gateway),
    ].map((r) => r.name)

    expect(names.filter((n) => gateway.some((m) => m.name === n)).toSorted()).toEqual(
      gateway.map((m) => m.name).toSorted(),
    )
  })

  it("filters by the model's words or the name a client calls it", () => {
    const [luna] = modelRowsOf(provider("cx", ["gpt-6-luna"]), gateway.slice(0, 2))

    expect(matchesFilter(luna!, "luna")).toBe(true)
    expect(matchesFilter(luna!, "CX/")).toBe(true)
    expect(matchesFilter(luna!, "sol")).toBe(false)
    expect(matchesFilter(luna!, " ")).toBe(true)
  })

  // Issue #1750: a Qoder model is shown by the full name Qoder's list gives it, and found by it as well as by its key.
  it("names and finds a Qoder model by its full name", () => {
    const cantus = { ...served("qoder/cmodel", ["qoder", "cmodel"]), display_name: "Cantus" }
    const [row] = modelRowsOf(provider("qoder", ["cmodel"]), [cantus])

    expect(rowTitle(row!)).toBe("Cantus")
    expect(matchesFilter(row!, "Cantus")).toBe(true)
    expect(matchesFilter(row!, "cant")).toBe(true)
    expect(matchesFilter(row!, "cmodel")).toBe(true)
    expect(matchesFilter(row!, "sonus")).toBe(false)
  })

  it("says one model, and nothing of none", () => {
    expect(modelsText(modelRowsOf(provider("cx", ["gpt-6-luna"]), []))).toBe("1 model")
    expect(modelsText([])).toBeUndefined()
  })
})
