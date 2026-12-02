import { describe, expect, it } from "vitest"

import type { Model } from "@/api/generated/types.gen"

import { choices, modelTitle } from "./model-choices"

const models: Model[] = [
  { provider: "opencode-go", name: "glm-5.3", kind: "opencode_go", hidden: true },
  { provider: "opencode-go", name: "minimax-m3", kind: "opencode_go", hidden: false },
]

const keys = (model: string) =>
  choices(models, model, "Default")
    .flatMap((g) => g.items)
    .map((c) => (c.gone ? `gone:${c.key}` : c.key))

describe("a model picker's choices (issue #1401)", () => {
  it("leaves out a model the owner hid", () => {
    expect(keys("")).toEqual(["", "opencode-go/minimax-m3"])
  })

  it("keeps a hidden model that is the one chosen, as a model of its provider and not one that is gone", () => {
    expect(keys("opencode-go/glm-5.3")).toEqual([
      "",
      "opencode-go/glm-5.3",
      "opencode-go/minimax-m3",
    ])
  })
})

// Qoder's models as the server lists them (issue #1750): each with the full name its list gives it.
const qoder: Model[] = [
  { provider: "qoder", name: "cmodel", kind: "qoder", hidden: false, display_name: "Cantus" },
  {
    provider: "qoder",
    name: "qmodel_38max",
    kind: "qoder",
    hidden: false,
    display_name: "Qwen3.8-Max",
  },
  {
    provider: "codex-subscription",
    name: "gpt-6.1-sol",
    kind: "codex_subscription",
    hidden: false,
  },
]

describe("a Qoder model's full name (issue #1750)", () => {
  it("is what its row says, its key kept as its id", () => {
    const rows = choices(qoder, "", "Default")
      .flatMap((g) => g.items)
      .map((c) => [c.name, c.id])

    expect(rows).toEqual([
      ["Default", ""],
      ["GPT-6.1-Sol", "gpt-6.1-sol"],
      ["Cantus", "cmodel"],
      ["Qwen3.8-Max", "qmodel_38max"],
    ])
  })

  it("names a model of a provider or a bare one, and a model of no full name by its id", () => {
    expect(modelTitle(qoder, "qoder", "cmodel")).toBe("Cantus")
    expect(modelTitle(qoder, "", "qmodel_38max")).toBe("Qwen3.8-Max")
    expect(modelTitle(qoder, "other", "cmodel")).toBe("cmodel")
    expect(modelTitle(qoder, "codex-subscription", "gpt-6.1-sol")).toBe("GPT-6.1-Sol")
  })
})
